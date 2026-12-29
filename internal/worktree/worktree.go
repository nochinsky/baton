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

// gitSafety are the -c options every git run gets. A worktree's gitdir is writable by
// the worker (its .git file lives inside the worktree), so hooks and fsmonitor must
// never come from it: host git would run a rewritten gitdir's post-commit hook or
// fsmonitor. Defence in depth — the sandbox also binds the .git file read-only, and the
// commands that run git in a worktree check the file first (checkGitDir).
var gitSafety = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}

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
	return runGitEnv(dir, nil, args...)
}

// runGitEnv is runGit with a chosen environment; a nil env inherits the process's, as
// exec.Command does. The extra environment is for plumbing that must not touch the
// user's index (WorkingChange's GIT_INDEX_FILE).
func runGitEnv(dir string, env []string, args ...string) gitResult {
	argv := append([]string{"-C", dir}, gitSafety...)
	argv = append(argv, args...)
	cmd := exec.Command("git", argv...)
	cmd.Env = env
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
	return gitOutEnv(dir, nil, args...)
}

// gitOutEnv is gitOut with a chosen environment, as runGitEnv is runGit.
func gitOutEnv(dir string, env []string, args ...string) ([]byte, error) {
	r := runGitEnv(dir, env, args...)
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
	argv := append([]string{"-C", dir}, gitSafety...)
	argv = append(argv, "apply", "--binary", "--whitespace=nowarn")
	cmd := exec.Command("git", argv...)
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

// errWorktreeGone is what checkGitDir returns when the worktree or its .git file does
// not exist: the run was cleaned or the worktree was deleted by hand, which is not
// tampering. Its callers propagate it as their own error.
var errWorktreeGone = errors.New("the worktree is gone (cleaned or deleted)")

// checkGitDir refuses to run git in a worktree whose .git file was changed. A worker
// could repoint the file at a gitdir it controls, and host git would then run that
// gitdir's hooks or fsmonitor. The file must still be the regular file `git worktree
// add` wrote, whose gitdir is <the repo's git common dir>/worktrees/<name>. A worktree
// (or .git file) that does not exist is not tampering: errWorktreeGone says so.
func checkGitDir(repo, wt string) error {
	if wt == "" {
		// A run that never got a worktree: never look for .git relative to the cwd.
		return errWorktreeGone
	}
	changed := errors.New("the worktree's .git was changed; not running git in it")
	gitFile := filepath.Join(wt, ".git")
	info, err := os.Lstat(gitFile)
	if err != nil {
		if os.IsNotExist(err) {
			return errWorktreeGone
		}
		return changed
	}
	if !info.Mode().IsRegular() {
		return changed
	}
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return changed
	}
	content := strings.TrimSpace(string(data))
	if !strings.HasPrefix(content, "gitdir: ") {
		return changed
	}
	dir := strings.TrimSpace(content[len("gitdir: "):])
	if dir == "" {
		return changed
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wt, dir)
	}
	out, err := gitOut(repo, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(repo, common)
	}
	commonAbs, err1 := filepath.Abs(common)
	dirAbs, err2 := filepath.Abs(dir)
	if err1 != nil || err2 != nil {
		return changed
	}
	// Resolve symlinks on both sides so a symlinked repo or state dir still compares.
	if r, err := filepath.EvalSymlinks(commonAbs); err == nil {
		commonAbs = r
	}
	if r, err := filepath.EvalSymlinks(dirAbs); err == nil {
		dirAbs = r
	}
	// `git worktree add` always points the file at <common dir>/worktrees/<name>.
	rel, err := filepath.Rel(filepath.Join(commonAbs, "worktrees"), dirAbs)
	if err != nil || rel == "." || strings.Contains(rel, string(filepath.Separator)) || strings.HasPrefix(rel, "..") {
		return changed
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

// ReadPaths are the paths git and the build need to work in dir, which may be a
// subdirectory or a linked worktree: the top level, the repository's git directory and
// the main checkout, where linked dependency directories point. None outside a repo.
func ReadPaths(dir string) []string {
	top, err := Toplevel(dir)
	if err != nil {
		return nil
	}
	out, err := gitOut(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return []string{top}
	}
	common := strings.TrimSpace(string(out))
	if filepath.Base(common) == ".git" {
		return []string{top, common, filepath.Dir(common)}
	}
	return []string{top, common}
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
func worktreesDir() (string, error) {
	d, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "worktrees"), nil
}

// Create adds the worktree and branch baton/<worker>/<id> for a run. With base empty it
// starts from HEAD plus a snapshot of the repo's uncommitted changes; with a base ref it
// starts from that ref alone. When anything after the `worktree add` fails, the worktree
// and branch are removed again before the error is returned.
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
	wd, err := worktreesDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return nil, err
	}
	wt := filepath.Join(wd, id)
	branch := "baton/" + worker + "/" + id
	if _, err := gitOut(repo, "worktree", "add", "-q", "-b", branch, wt, baseSHA); err != nil {
		return nil, err
	}
	undo := func() {
		runGit(repo, "worktree", "remove", "--force", wt)
		runGit(repo, "worktree", "prune")
		runGit(repo, "branch", "-q", "-D", branch)
	}
	t := &Tree{Repo: repo, Worktree: wt, Branch: branch, Base: baseSHA, Start: baseSHA, Linked: []string{}}
	if base == "" {
		start, err := snapshotFn(repo, wt)
		if err != nil {
			undo()
			return nil, err
		}
		t.Start = start
	}
	linked, err := LinkDeps(repo, wt)
	if err != nil {
		undo()
		return nil, err
	}
	t.Linked = linked
	return t, nil
}

// snapshotFn is Snapshot, as a variable so a test can make it fail: Create must then
// leave no worktree or branch behind.
var snapshotFn = Snapshot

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
		info, err := os.Lstat(src)
		if err != nil {
			continue
		}
		dst := filepath.Join(wt, rel)
		switch {
		case info.Mode().IsRegular():
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if err := copyFile(src, dst, info.Mode()); err != nil {
				return "", err
			}
		case info.Mode()&os.ModeSymlink != 0:
			// Recreate the symlink as a symlink with the same target: following it
			// would copy the target's content into the worker-readable worktree,
			// leaking a file from outside the repo.
			target, err := os.Readlink(src)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			os.Remove(dst) // replace a tracked file at the same path, as copyFile overwrites
			if err := os.Symlink(target, dst); err != nil {
				return "", err
			}
		default:
			// Anything else (a fifo, socket, device, directory) is skipped.
			continue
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
// and diffstat in res. No changes is not an error. The changed-file list is built with
// rename detection off (--no-renames): a file renamed to an innocent-looking name still
// shows under its old name, so the review's secret path filter can exclude it.
func CommitEdits(res *run.Record, worker string) error {
	if err := checkGitDir(res.Repo, res.Worktree); err != nil {
		return err
	}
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
	files, err := filesBetween(wt, res.Start, res.Commit)
	if err != nil {
		return err
	}
	res.Files = files
	out, err := gitOut(wt, "diff", "--shortstat", res.Start, res.Commit)
	if err != nil {
		return err
	}
	diffstat := strings.TrimSpace(string(out))
	if diffstat == "" {
		diffstat = "no changes"
	}
	res.Diffstat = diffstat
	return recordIgnored(res)
}

// recordIgnored deletes the leftovers and lists in res.Ignored what else is in the
// worktree but not in the commit, because the repo ignores it. The diff can't show
// those files, and a check run in the worktree can execute them: a stale .pyc beats its
// source, and a worker can put a node_modules of its own in the linked one's place.
func recordIgnored(res *run.Record) error {
	clean := []string{"clean", "-ffdxq", "--"}
	for _, l := range leftovers {
		clean = append(clean, ":(glob)**/"+l)
	}
	if _, err := gitOut(res.Worktree, clean...); err != nil {
		return err
	}
	out, err := gitOut(res.Worktree, "status", "--porcelain", "-z", "--ignored", "--no-renames")
	if err != nil {
		return err
	}
	res.Ignored = nil
	for _, e := range strings.Split(string(out), "\x00") {
		if len(e) < 4 {
			continue
		}
		name := strings.TrimSuffix(e[3:], "/") // "!! path/" ignored, "?? path" untracked
		if slices.Contains(res.Linked, name) {
			if to, err := os.Readlink(filepath.Join(res.Worktree, name)); err == nil && to == filepath.Join(res.Repo, name) {
				continue // still baton's own link
			}
		}
		res.Ignored = append(res.Ignored, e[3:])
	}
	return nil
}

// diffBetween returns the full diff between two tree-ish refs in dir.
func diffBetween(dir, from, to string) ([]byte, error) {
	return gitOut(dir, "diff", from, to)
}

// diffBetweenPaths returns the diff between two tree-ish refs limited to the given
// paths, so a review prompt can leave secret-looking files out. No paths means an empty
// diff, not the whole diff. Paths are literal: --literal-pathspecs keeps glob characters
// and pathspec magic in a file name from matching other files. Rename detection is off
// (--no-renames): a rename shows up as a deletion and an addition, so the caller must
// leave out both sides of a secret's rename (renamesBetween).
func diffBetweenPaths(dir, from, to string, paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := append([]string{"--literal-pathspecs", "diff", "--no-renames", from, to, "--"}, paths...)
	return gitOut(dir, args...)
}

// filesBetween returns the paths that differ between two tree-ish refs, with rename
// detection off (--no-renames): a file renamed to an innocent-looking name still shows
// under its old name, so the review's secret path filter can exclude it.
func filesBetween(dir, from, to string) ([]string, error) {
	// -z: raw paths, NUL-separated; without it git C-quotes a name with non-ASCII bytes,
	// tabs or quotes ("caf\303\251.txt"), which then matches no file as a pathspec.
	out, err := gitOut(dir, "diff", "--no-renames", "--name-only", "-z", from, to)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// renamesBetween returns the renames between two tree-ish refs as old, new pairs, with
// git's rename detection on. The changed-file list has it off, so a renamed file shows
// up as two unrelated paths; a review prompt that leaves out a secret-looking path needs
// the pairs to leave out its new name too, whose added lines carry the whole content.
func renamesBetween(dir, from, to string) ([][2]string, error) {
	out, err := gitOut(dir, "diff", "-M", "-z", "--name-status", "--diff-filter=R", from, to)
	if err != nil {
		return nil, err
	}
	// -z output: "R<score>\0old\0new\0" per rename
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var pairs [][2]string
	for i := 0; i+2 < len(fields); i += 3 {
		if strings.HasPrefix(fields[i], "R") {
			pairs = append(pairs, [2]string{fields[i+1], fields[i+2]})
		}
	}
	return pairs, nil
}

// Diff returns the run's full diff, start..commit.
func Diff(res *run.Record) ([]byte, error) {
	if err := checkGitDir(res.Repo, res.Worktree); err != nil {
		return nil, err
	}
	return diffBetween(res.Worktree, res.Start, res.Commit)
}

// DiffPaths returns the run's diff (start..commit) limited to the given paths, so a
// review prompt can leave secret-looking files out. No paths means an empty diff, not
// the whole diff. Paths are literal and rename detection is off, as diffBetweenPaths
// documents.
func DiffPaths(res *run.Record, paths []string) ([]byte, error) {
	if err := checkGitDir(res.Repo, res.Worktree); err != nil {
		return nil, err
	}
	return diffBetweenPaths(res.Worktree, res.Start, res.Commit, paths)
}

// Renames returns the run's renames (start..commit) as old, new pairs, with git's
// rename detection on, as renamesBetween documents.
func Renames(res *run.Record) ([][2]string, error) {
	if err := checkGitDir(res.Repo, res.Worktree); err != nil {
		return nil, err
	}
	return renamesBetween(res.Worktree, res.Start, res.Commit)
}

// Change is a repo's working-tree change against a base ref, as `baton review
// --changes` reviews it: Tree is the tree of the working tree's state and the methods
// diff it against Base. Building it touches neither the user's index nor the working
// tree.
type Change struct {
	Repo string
	Base string // the base ref, as given
	Tree string // the sha of the working tree's state
}

// WorkingChange builds the Change for repo against base. The tree is built without
// touching the user's index or working tree: a temporary index file (GIT_INDEX_FILE in
// a temp dir) is filled from HEAD, `git add -A` stages the working tree's state into
// it — tracked edits and deletions plus untracked files that are not ignored — and
// `git write-tree` writes it out. The tree objects land in the repo's object store,
// which is append-only. Diffing base against that tree then shows everything in the
// working tree that differs from base, committed since base included.
func WorkingChange(repo, base string) (*Change, error) {
	// base goes into git diff's argv as typed: refuse an option, and anything that
	// is not a commit, before it gets there.
	if strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("--base %q is not a ref", base)
	}
	if _, err := gitOut(repo, "rev-parse", "--verify", "-q", base+"^{commit}"); err != nil {
		return nil, fmt.Errorf("--base %q is not a commit in %s", base, repo)
	}
	tmp, err := os.MkdirTemp("", "baton-review-index-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	// GIT_INDEX_FILE goes last: with a duplicate key exec keeps the last value.
	env := append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
	if _, err := gitOutEnv(repo, env, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := gitOutEnv(repo, env, "add", "-A"); err != nil {
		return nil, err
	}
	out, err := gitOutEnv(repo, env, "write-tree")
	if err != nil {
		return nil, err
	}
	return &Change{Repo: repo, Base: base, Tree: strings.TrimSpace(string(out))}, nil
}

// Diff returns the change's full diff, base..tree. Both sides are tree-ish, so the
// user's index is not read.
func (c *Change) Diff() ([]byte, error) {
	return diffBetween(c.Repo, c.Base, c.Tree)
}

// Files returns the change's changed-file list, rename detection off, as filesBetween
// documents.
func (c *Change) Files() ([]string, error) {
	return filesBetween(c.Repo, c.Base, c.Tree)
}

// DiffPaths returns the change's diff limited to the given paths, as diffBetweenPaths
// documents.
func (c *Change) DiffPaths(paths []string) ([]byte, error) {
	return diffBetweenPaths(c.Repo, c.Base, c.Tree, paths)
}

// Renames returns the change's rename pairs, rename detection on, as renamesBetween
// documents.
func (c *Change) Renames() ([][2]string, error) {
	return renamesBetween(c.Repo, c.Base, c.Tree)
}

// Apply puts the run's diff into the repo's working copy, unstaged and uncommitted. It
// first commits any edits made in the worktree since the run. When the diff doesn't
// apply cleanly nothing is changed.
func Apply(res *run.Record) error {
	if err := checkGitDir(res.Repo, res.Worktree); err != nil {
		return err
	}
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
// record cleaned. It returns an error when the worktree could not be removed and is
// still there, or the branch could not be deleted and still exists; Cleaned is set only
// on success.
func Clean(res *run.Record, keepBranch bool) error {
	repo := res.Repo
	wt := res.Worktree
	if _, err := os.Stat(wt); err == nil {
		if _, err := gitOut(repo, "worktree", "remove", "--force", wt); err != nil {
			if _, stillThere := os.Stat(wt); stillThere == nil {
				return fmt.Errorf("could not remove the worktree %s: %v", wt, err)
			}
			// The worktree is gone anyway (removed by hand): the prune below drops the
			// stale registration, so this is not an error.
		}
	}
	runGit(repo, "worktree", "prune")
	if res.Worktree == "" && res.Branch == "" {
		// A run that failed before its worktree existed: there is nothing to remove.
		res.Cleaned = "nothing"
		return nil
	}
	if !keepBranch && res.Branch != "" {
		if _, err := gitOut(repo, "branch", "-q", "-D", res.Branch); err != nil {
			// Deleting a branch that is already gone fails; that is only an error when
			// the branch still exists.
			r := runGit(repo, "show-ref", "--verify", "-q", "refs/heads/"+res.Branch)
			if r.err != nil || r.code == 0 {
				return fmt.Errorf("could not delete the branch %s: %v", res.Branch, err)
			}
		}
	}
	if keepBranch {
		res.Cleaned = "worktree"
	} else {
		res.Cleaned = "worktree and branch"
	}
	return nil
}
