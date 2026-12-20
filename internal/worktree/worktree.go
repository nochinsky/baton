// Package worktree does the git parts of a write run: the worktree and its branch, the
// snapshot of the repo's uncommitted changes, committing the worker's edits, and the
// diff, apply and clean commands. It is a port of vibe-task's git helpers.
package worktree

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
)

// gitID is the identity baton commits with.
var gitID = []string{"-c", "user.name=baton", "-c", "user.email=baton@localhost", "-c", "commit.gpgsign=false"}

// depDirs are linked from the main checkout into the worktree when gitignored.
var depDirs = []string{"node_modules", ".venv", "venv"}

// gitResult is one git run's output.
type gitResult struct {
	out    []byte
	stderr string
	code   int
	err    error // the command didn't start (e.g. no git installed)
}

func runGit(dir string, args ...string) gitResult {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	r := gitResult{out: out.Bytes(), stderr: errBuf.String()}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			r.code = ee.ExitCode()
		} else {
			r.err = err
			r.code = -1
		}
	}
	return r
}

// gitOut runs git -C dir with args and returns stdout; a non-zero exit is an error that
// quotes the stderr, as vibe-task's git() died with.
func gitOut(dir string, args ...string) ([]byte, error) {
	r := runGit(dir, args...)
	if r.err != nil {
		return nil, r.err
	}
	if r.code != 0 {
		return nil, fmt.Errorf("git %s failed: %s", strings.Join(args[:min(3, len(args))], " "), strings.TrimSpace(r.stderr))
	}
	return r.out, nil
}

// gitApply runs git -C dir apply --binary --whitespace=nowarn with patch on stdin; the
// error is git's stderr.
func gitApply(dir string, patch []byte) error {
	cmd := exec.Command("git", "-C", dir, "apply", "--binary", "--whitespace=nowarn")
	cmd.Stdin = bytes.NewReader(patch)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("%s", strings.TrimSpace(errBuf.String()))
		}
		return err
	}
	return nil
}

// Toplevel resolves dir to the top level of its git repository.
func Toplevel(dir string) (string, error) {
	out, err := gitOut(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// HasCommits reports whether the repo has a HEAD commit.
func HasCommits(repo string) bool {
	return strings.TrimSpace(string(runGit(repo, "rev-parse", "--verify", "-q", "HEAD").out)) != ""
}

// OptedOut reports whether the repo refused the worker: git config baton.<worker> is
// false, 0, off or no.
func OptedOut(dir, worker string) bool {
	v := strings.ToLower(strings.TrimSpace(string(runGit(dir, "config", "--get", "baton."+worker).out)))
	switch v {
	case "false", "0", "off", "no":
		return true
	}
	return false
}

// Tree is a write run's worktree.
type Tree struct {
	Repo     string
	Worktree string
	Branch   string
	Base     string   // the sha of --base (or HEAD)
	Start    string   // the sha the run's diff is measured from
	Linked   []string // dep dirs symlinked in
}

// worktreesDir is where write runs' worktrees live.
func worktreesDir() string { return filepath.Join(config.StateDir(), "worktrees") }

// Create adds the worktree and branch baton/<worker>/<id> for a run. With base empty it
// starts from HEAD plus a snapshot of the repo's uncommitted changes; with a base ref it
// starts from that ref alone.
func Create(repo, id, worker, base string) (*Tree, error) {
	ref := base
	if ref == "" {
		ref = "HEAD"
	}
	out, err := gitOut(repo, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	baseSHA := strings.TrimSpace(string(out))
	if err := os.MkdirAll(worktreesDir(), 0o755); err != nil {
		return nil, err
	}
	wt := filepath.Join(worktreesDir(), id)
	branch := "baton/" + worker + "/" + id
	if _, err := gitOut(repo, "worktree", "add", "-q", "-b", branch, wt, baseSHA); err != nil {
		return nil, err
	}
	t := &Tree{Repo: repo, Worktree: wt, Branch: branch, Base: baseSHA, Start: baseSHA, Linked: []string{}}
	if base == "" {
		start, err := Snapshot(repo, wt)
		if err != nil {
			return nil, err
		}
		t.Start = start
	}
	linked, err := LinkDeps(repo, wt)
	if err != nil {
		return nil, err
	}
	t.Linked = linked
	return t, nil
}

// Snapshot copies the repo's uncommitted state (tracked edits + untracked files) into
// the worktree and commits it; it returns the worktree's new HEAD.
func Snapshot(repo, wt string) (string, error) {
	patch, err := gitOut(repo, "diff", "--binary", "HEAD")
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(patch)) > 0 {
		if err := gitApply(wt, patch); err != nil {
			return "", fmt.Errorf("could not copy uncommitted changes into the worktree: %v", err)
		}
	}
	out, err := gitOut(repo, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" {
			continue
		}
		src := filepath.Join(repo, rel)
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		dst := filepath.Join(wt, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		if err := copyFile(src, dst, info.Mode()); err != nil {
			return "", err
		}
	}
	if _, err := gitOut(wt, "add", "-A"); err != nil {
		return "", err
	}
	if runGit(wt, "diff", "--cached", "--quiet").code != 0 {
		args := append(slices.Clone(gitID), "commit", "-q", "--no-verify", "-m", "snapshot of the uncommitted working copy")
		if _, err := gitOut(wt, args...); err != nil {
			return "", err
		}
	}
	out, err = gitOut(wt, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// copyFile copies src to dst with src's permission bits, as shutil.copy2 did.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// LinkDeps symlinks the gitignored dep dirs (node_modules, .venv, venv) from the repo
// into the worktree and returns the linked names.
func LinkDeps(repo, wt string) ([]string, error) {
	linked := []string{}
	for _, name := range depDirs {
		src := filepath.Join(repo, name)
		dst := filepath.Join(wt, name)
		if info, err := os.Stat(src); err != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if runGit(repo, "check-ignore", "-q", name).code != 0 {
			continue
		}
		if err := os.Symlink(src, dst); err != nil {
			return nil, err
		}
		linked = append(linked, name)
	}
	return linked, nil
}

// leftovers are build and test by-products that running a worker's checks leaves in the
// worktree (the coordinator runs them outside the sandbox, where nothing stops Python
// writing bytecode). They are never staged, even in a repo whose .gitignore misses them.
var leftovers = []string{"__pycache__", "*.pyc", ".pytest_cache", ".mypy_cache", ".ruff_cache"}

// CommitEdits stages the worktree's changes (but not the linked dep dirs or leftovers)
// and commits them as "<worker>: <title>" (+ " (round N)"), then records commit, files
// and diffstat in res. No changes is not an error.
func CommitEdits(res *run.Record, worker string) error {
	wt := res.Worktree
	add := []string{"add", "-A", "--", "."}
	for _, l := range leftovers {
		add = append(add, ":(exclude,glob)**/"+l, ":(exclude,glob)**/"+l+"/**")
	}
	if _, err := gitOut(wt, add...); err != nil {
		return err
	}
	for _, name := range res.Linked {
		runGit(wt, "rm", "-q", "--cached", "--ignore-unmatch", name)
	}
	if runGit(wt, "diff", "--cached", "--quiet").code != 0 {
		msg := worker + ": " + res.Title
		if res.Rounds > 1 {
			msg += fmt.Sprintf(" (round %d)", res.Rounds)
		}
		args := append(slices.Clone(gitID), "commit", "-q", "--no-verify", "-m", msg)
		if _, err := gitOut(wt, args...); err != nil {
			return err
		}
	}
	head, err := gitOut(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	res.Commit = strings.TrimSpace(string(head))
	out, err := gitOut(wt, "diff", "--name-only", res.Start, res.Commit)
	if err != nil {
		return err
	}
	files := []string{}
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f != "" {
			files = append(files, f)
		}
	}
	res.Files = files
	out, err = gitOut(wt, "diff", "--shortstat", res.Start, res.Commit)
	if err != nil {
		return err
	}
	diffstat := strings.TrimSpace(string(out))
	if diffstat == "" {
		diffstat = "no changes"
	}
	res.Diffstat = diffstat
	return nil
}

// Diff returns the run's full diff, start..commit.
func Diff(res *run.Record) ([]byte, error) {
	return gitOut(res.Worktree, "diff", res.Start, res.Commit)
}

// DiffPaths returns the run's diff (start..commit) limited to the given paths, so a
// review prompt can leave secret-looking files out. No paths means an empty diff, not
// the whole diff. Paths are literal: --literal-pathspecs keeps glob characters and
// pathspec magic in a file name from matching other files.
func DiffPaths(res *run.Record, paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := append([]string{"--literal-pathspecs", "diff", res.Start, res.Commit, "--"}, paths...)
	return gitOut(res.Worktree, args...)
}

// Apply puts the run's diff into the repo's working copy, unstaged and uncommitted. It
// first commits any edits made in the worktree since the run. When the diff doesn't
// apply cleanly nothing is changed.
func Apply(res *run.Record) error {
	if err := CommitEdits(res, res.Worker); err != nil {
		return err
	}
	patch, err := gitOut(res.Worktree, "diff", "--binary", res.Start, res.Commit)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(patch)) == 0 {
		return fmt.Errorf("the worker changed nothing; use `baton clean`")
	}
	if err := gitApply(res.Repo, patch); err != nil {
		return fmt.Errorf("the diff doesn't apply cleanly to the working copy (it changed since the run started):\n%v\nNothing was changed. Merge by hand from branch %s or `baton diff %s`",
			err, res.Branch, res.ID)
	}
	return nil
}

// Clean removes the run's worktree (and the branch, unless keepBranch) and marks the
// record cleaned.
func Clean(res *run.Record, keepBranch bool) {
	repo := res.Repo
	wt := res.Worktree
	if _, err := os.Stat(wt); err == nil {
		runGit(repo, "worktree", "remove", "--force", wt)
	}
	runGit(repo, "worktree", "prune")
	if !keepBranch {
		runGit(repo, "branch", "-q", "-D", res.Branch)
	}
	if keepBranch {
		res.Cleaned = "worktree"
	} else {
		res.Cleaned = "worktree and branch"
	}
}
