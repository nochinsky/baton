package worktree

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func commitAll(t *testing.T, repo, msg string) {
	t.Helper()
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", msg)
}

func newRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "add a")
	return repo
}

func TestToplevelAndHasCommits(t *testing.T) {
	repo := newRepo(t)
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	top, err := Toplevel(sub)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(repo)
	got, _ := filepath.EvalSymlinks(top)
	if got != want {
		t.Errorf("toplevel %q, want %q", top, repo)
	}
	if !HasCommits(repo) {
		t.Error("repo has commits")
	}
	empty := t.TempDir()
	git(t, empty, "init", "-q")
	if HasCommits(empty) {
		t.Error("empty repo has no commits")
	}
}

func TestOptedOut(t *testing.T) {
	repo := newRepo(t)
	if OptedOut(repo, "mistral") {
		t.Error("unset → not opted out")
	}
	for _, v := range []string{"false", "0", "off", "no", "FALSE"} {
		git(t, repo, "config", "baton.mistral", v)
		if !OptedOut(repo, "mistral") {
			t.Errorf("%q → opted out", v)
		}
	}
	for _, v := range []string{"true", "1", "yes"} {
		git(t, repo, "config", "baton.mistral", v)
		if OptedOut(repo, "mistral") {
			t.Errorf("%q → not opted out", v)
		}
	}
}

func TestCreateSnapshotCommitApplyClean(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	// uncommitted state: an edit, an untracked file, a gitignored dep dir
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}

	tree, err := Create(repo, "0101-010101-test", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	if tree.Branch != "baton/mistral/0101-010101-test" {
		t.Errorf("branch %q", tree.Branch)
	}
	// the worktree contains the uncommitted changes
	if data, _ := os.ReadFile(filepath.Join(tree.Worktree, "a.txt")); string(data) != "one\ntwo\n" {
		t.Errorf("worktree a.txt: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(tree.Worktree, "b.txt")); string(data) != "new\n" {
		t.Errorf("worktree b.txt: %q", data)
	}
	// the dep dir is linked, not copied
	info, err := os.Lstat(filepath.Join(tree.Worktree, "node_modules"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("node_modules not a symlink: %v", err)
	}
	if len(tree.Linked) != 1 || tree.Linked[0] != "node_modules" {
		t.Errorf("linked: %v", tree.Linked)
	}
	if tree.Start == tree.Base {
		t.Errorf("start == base: no snapshot commit was made")
	}

	// the worker edits, then baton commits them; running the checks left bytecode behind
	if err := os.WriteFile(filepath.Join(tree.Worktree, "c.txt"), []byte("worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"__pycache__/c.cpython-314.pyc", "pkg/__pycache__/m.pyc", "x.pyc", ".pytest_cache/v/x"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree.Worktree, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree.Worktree, p), []byte("junk"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res := &run.Record{
		ID: "0101-010101-test", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Base: tree.Base, Title: "test", Start: tree.Start,
		Linked: tree.Linked, Rounds: 1,
	}
	if err := CommitEdits(res, "mistral"); err != nil {
		t.Fatal(err)
	}
	if res.Commit == "" || res.Commit == tree.Start {
		t.Errorf("commit: %q", res.Commit)
	}
	if got := strings.Join(res.Files, ","); got != "c.txt" {
		t.Errorf("files: %q", got)
	}
	if msg := strings.TrimSpace(git(t, tree.Worktree, "log", "--format=%s", "-1")); msg != "mistral: test" {
		t.Errorf("commit message %q", msg)
	}
	// the linked dep dir is not committed
	if out := git(t, tree.Worktree, "ls-files"); strings.Contains(out, "node_modules") {
		t.Errorf("node_modules committed:\n%s", out)
	}

	// round 2 adds " (round 2)" to the message
	if err := os.WriteFile(filepath.Join(tree.Worktree, "c.txt"), []byte("worker\nmore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res.Rounds = 2
	if err := CommitEdits(res, "mistral"); err != nil {
		t.Fatal(err)
	}
	if msg := strings.TrimSpace(git(t, tree.Worktree, "log", "--format=%s", "-1")); msg != "mistral: test (round 2)" {
		t.Errorf("round 2 message %q", msg)
	}

	// diff and apply
	patch, err := Diff(res)
	if err != nil || !strings.Contains(string(patch), "c.txt") {
		t.Errorf("diff: %v\n%s", err, patch)
	}
	if err := Apply(res); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "c.txt")); string(data) != "worker\nmore\n" {
		t.Errorf("applied c.txt: %q", data)
	}
	// applied unstaged
	if out := git(t, repo, "status", "--porcelain"); !strings.Contains(out, "?? c.txt") {
		t.Errorf("status:\n%s", out)
	}

	// clean removes the worktree and the branch
	Clean(res, false)
	if _, err := os.Stat(tree.Worktree); !os.IsNotExist(err) {
		t.Errorf("worktree not removed")
	}
	if out := git(t, repo, "branch", "--list", "baton/*"); strings.TrimSpace(out) != "" {
		t.Errorf("branch not deleted: %q", out)
	}
	if res.Cleaned != "worktree and branch" {
		t.Errorf("cleaned: %q", res.Cleaned)
	}
}

func TestDiffPaths(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	start := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "change")
	commit := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	// the record's worktree is a genuine linked worktree, as `baton write` creates it:
	// the diff commands validate the worktree's .git file, and the main checkout's .git
	// is a directory, which the validation refuses
	tree, err := Create(repo, "0101-010101-diffpaths", "mistral", commit)
	if err != nil {
		t.Fatal(err)
	}
	defer Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	res := &run.Record{
		Repo:     repo,
		Worktree: tree.Worktree,
		Start:    start,
		Commit:   commit,
	}
	// a subset of the changed files
	patch, err := DiffPaths(res, []string{"a.txt"})
	if err != nil || !strings.Contains(string(patch), "a.txt") || strings.Contains(string(patch), "b.txt") {
		t.Errorf("DiffPaths(a.txt): %v\n%s", err, patch)
	}
	// no paths is an empty diff, not the whole diff
	patch, err = DiffPaths(res, nil)
	if err != nil || len(patch) != 0 {
		t.Errorf("DiffPaths(nil): %v\n%s", err, patch)
	}
}

// TestCommitEditsNoRenames is robustness C1 item 7: the changed-file list is built with
// rename detection off, so a secret file renamed to an innocent name still shows under
// its old name (.env deleted, config.txt added) and the review's path filter can exclude
// it; the path-limited diff runs with rename detection off too, so it never pairs a
// listed path with an unlisted one.
func TestCommitEditsNoRenames(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "add .env")
	tree, err := Create(repo, "0101-010101-rename", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	defer Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	// the worker renames .env to config.txt
	git(t, tree.Worktree, "mv", ".env", "config.txt")
	res := &run.Record{
		ID: "0101-010101-rename", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	if err := CommitEdits(res, "mistral"); err != nil {
		t.Fatal(err)
	}
	// with rename detection the list would show only config.txt; with --no-renames it
	// shows .env deleted and config.txt added
	if got := strings.Join(res.Files, ","); got != ".env,config.txt" {
		t.Errorf("files: %q, want .env,config.txt", got)
	}
	// the path-limited diff shows .env deleted, not a paired rename
	patch, err := DiffPaths(res, []string{".env", "config.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), "deleted file mode") || strings.Contains(string(patch), "rename from") {
		t.Errorf("DiffPaths shows a paired rename:\n%s", patch)
	}
}

func TestCreateFromBaseSkipsSnapshot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree, err := Create(repo, "0101-010101-base", "mistral", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tree.Start != tree.Base {
		t.Errorf("with --base, start %q should be base %q", tree.Start, tree.Base)
	}
	// the uncommitted change is not copied
	if data, _ := os.ReadFile(filepath.Join(tree.Worktree, "a.txt")); string(data) != "one\n" {
		t.Errorf("worktree a.txt: %q", data)
	}
	Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
}

func TestApplyConflictLeavesRepoUnchanged(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	tree, err := Create(repo, "0101-010101-conflict", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Worktree, "c.txt"), []byte("worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := &run.Record{
		ID: "0101-010101-conflict", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	if err := CommitEdits(res, "mistral"); err != nil {
		t.Fatal(err)
	}
	// the repo grew a conflicting file since the run
	if err := os.WriteFile(filepath.Join(repo, "c.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = Apply(res)
	if err == nil || !strings.Contains(err.Error(), "doesn't apply cleanly") {
		t.Fatalf("apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "c.txt")); string(data) != "mine\n" {
		t.Errorf("repo file changed: %q", data)
	}
	Clean(res, false)
}

// TestCommitEditsRefusesChangedGitFile is fix 1's host half: a worktree whose .git file
// was rewritten to point at a gitdir outside the repo's common dir is refused, and
// nothing is committed.
func TestCommitEditsRefusesChangedGitFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	tree, err := Create(repo, "0101-010101-gitfile", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Worktree, "c.txt"), []byte("worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the worker repoints the worktree's .git at a gitdir it controls
	gitFile := filepath.Join(tree.Worktree, ".git")
	orig, err := os.ReadFile(gitFile)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	git(t, elsewhere, "init", "-q")
	if err := os.WriteFile(gitFile, []byte("gitdir: "+filepath.Join(elsewhere, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := &run.Record{
		ID: "0101-010101-gitfile", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	err = CommitEdits(res, "mistral")
	if err == nil || !strings.Contains(err.Error(), "the worktree's .git was changed") {
		t.Errorf("CommitEdits with a rewritten .git: %v", err)
	}
	if _, err := Diff(res); err == nil || !strings.Contains(err.Error(), "the worktree's .git was changed") {
		t.Errorf("Diff with a rewritten .git: %v", err)
	}
	// nothing is committed: the branch did not move and no commit was recorded
	if head := strings.TrimSpace(git(t, repo, "rev-parse", tree.Branch)); head != tree.Start {
		t.Errorf("branch moved to %s, want %s", head, tree.Start)
	}
	if res.Commit != "" {
		t.Errorf("commit recorded: %q", res.Commit)
	}
	// a gitdir inside the repo's own git dir, but not a worktrees/<name> entry, is refused
	// too: the repo's .git itself would bring the main checkout's hooks and config
	commonDir := filepath.Join(repo, ".git")
	for _, d := range []string{commonDir, filepath.Join(commonDir, "hooks"), filepath.Join(commonDir, "worktrees")} {
		if err := os.WriteFile(gitFile, []byte("gitdir: "+d+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Diff(res); err == nil || !strings.Contains(err.Error(), "the worktree's .git was changed") {
			t.Errorf("Diff with gitdir %s: %v", d, err)
		}
	}
	// restore the .git file so the worktree can be removed again
	if err := os.WriteFile(gitFile, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
}

// TestMissingWorktreeIsNotTampering is robustness C2 item 5: a worktree (or its .git
// file) that does not exist is reported as gone — cleaned or deleted by hand — not as
// a changed .git file, by every checkGitDir caller.
func TestMissingWorktreeIsNotTampering(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	tree, err := Create(repo, "0101-010101-gone", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	res := &run.Record{
		ID: "0101-010101-gone", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	callers := map[string]func() error{
		"Diff":        func() error { _, err := Diff(res); return err },
		"DiffPaths":   func() error { _, err := DiffPaths(res, []string{"a.txt"}); return err },
		"CommitEdits": func() error { return CommitEdits(res, "mistral") },
		"Apply":       func() error { return Apply(res) },
	}
	// the whole worktree deleted by hand, as a clean would leave it
	if err := os.RemoveAll(tree.Worktree); err != nil {
		t.Fatal(err)
	}
	for name, fn := range callers {
		if err := fn(); err == nil || !strings.Contains(err.Error(), "the worktree is gone (cleaned or deleted)") {
			t.Errorf("%s with a missing worktree: %v", name, err)
		}
	}
	// the worktree directory exists but its .git file is gone: the same message
	tree2, err := Create(repo, "0101-010101-gone2", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	res.Worktree = tree2.Worktree
	res.Branch = tree2.Branch
	if err := os.Remove(filepath.Join(tree2.Worktree, ".git")); err != nil {
		t.Fatal(err)
	}
	for name, fn := range callers {
		if err := fn(); err == nil || !strings.Contains(err.Error(), "the worktree is gone (cleaned or deleted)") {
			t.Errorf("%s with a missing .git file: %v", name, err)
		}
	}
}

// TestCommitEditsRunsNoHooks is fix 1's defence in depth: every git run in a worktree
// gets -c core.hooksPath=/dev/null, so a post-commit hook (which --no-verify does not
// skip) never runs on the host.
func TestCommitEditsRunsNoHooks(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	tree, err := Create(repo, "0101-010101-hooks", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	defer Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	// install the hook in the common hooks dir and in the per-worktree gitdir's hooks
	// dir, so the test holds whichever one git reads for a linked worktree
	data, err := os.ReadFile(filepath.Join(tree.Worktree, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir:"))
	for _, dir := range []string{filepath.Join(repo, ".git", "hooks"), filepath.Join(gitDir, "hooks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "post-commit"), []byte("#!/bin/sh\necho ran >> "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree.Worktree, "c.txt"), []byte("worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := &run.Record{
		ID: "0101-010101-hooks", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	if err := CommitEdits(res, "mistral"); err != nil {
		t.Fatal(err)
	}
	if res.Commit == tree.Start {
		t.Fatal("no commit was made")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the post-commit hook ran on the host: %v", err)
	}
}

// TestSnapshotSymlinkNotFollowed is fix 6: an untracked symlink is recreated as a
// symlink with the same target, never copied by content — following it would leak the
// target's content into the worker-readable worktree and into the snapshot commit.
func TestSnapshotSymlinkNotFollowed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "id_rsa")
	if err := os.WriteFile(secret, []byte("SECRET KEY MATERIAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(repo, "leak")); err != nil {
		t.Fatal(err)
	}
	tree, err := Create(repo, "0101-010101-symlink", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	defer Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	dst := filepath.Join(tree.Worktree, "leak")
	info, err := os.Lstat(dst)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("leak is not a symlink in the worktree: %v %v", info, err)
	}
	if target, _ := os.Readlink(dst); target != secret {
		t.Errorf("symlink target %q, want %q", target, secret)
	}
	// the snapshot commit stores the link, not the target's content
	if out := git(t, tree.Worktree, "show", "HEAD:leak"); strings.Contains(out, "SECRET KEY MATERIAL") {
		t.Errorf("the target's content was committed:\n%s", out)
	}
}

// TestCreateFailureLeavesNoWorktree is fix 8: when anything after `git worktree add`
// fails, the worktree and the branch are removed again before the error is returned.
func TestCreateFailureLeavesNoWorktree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	old := snapshotFn
	snapshotFn = func(repo, wt string) (string, error) { return "", errors.New("injected snapshot failure") }
	t.Cleanup(func() { snapshotFn = old })
	_, err := Create(repo, "0101-010101-fail", "mistral", "")
	if err == nil || !strings.Contains(err.Error(), "injected snapshot failure") {
		t.Fatalf("Create: %v", err)
	}
	wd, werr := worktreesDir()
	if werr != nil {
		t.Fatal(werr)
	}
	if _, serr := os.Stat(filepath.Join(wd, "0101-010101-fail")); !os.IsNotExist(serr) {
		t.Errorf("worktree left behind: %v", serr)
	}
	if out := git(t, repo, "branch", "--list", "baton/mistral/0101-010101-fail"); strings.TrimSpace(out) != "" {
		t.Errorf("branch left behind: %q", out)
	}
	if out := git(t, repo, "worktree", "list", "--porcelain"); strings.Contains(out, "0101-010101-fail") {
		t.Errorf("worktree still registered:\n%s", out)
	}
}

// TestCleanReportsFailures is fix 5: Clean returns an error when the worktree cannot be
// removed (and is still there) or the branch cannot be deleted, and sets Cleaned only on
// success.
func TestCleanReportsFailures(t *testing.T) {
	t.Run("locked worktree", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		repo := newRepo(t)
		tree, err := Create(repo, "0101-010101-locked", "mistral", "")
		if err != nil {
			t.Fatal(err)
		}
		git(t, repo, "worktree", "lock", tree.Worktree)
		res := &run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}
		err = Clean(res, false)
		if err == nil || !strings.Contains(err.Error(), "could not remove the worktree") {
			t.Fatalf("Clean of a locked worktree: %v", err)
		}
		if res.Cleaned != "" {
			t.Errorf("cleaned set despite the failure: %q", res.Cleaned)
		}
		if _, serr := os.Stat(tree.Worktree); serr != nil {
			t.Errorf("worktree gone despite the error: %v", serr)
		}
		git(t, repo, "worktree", "unlock", tree.Worktree)
		if err := Clean(res, false); err != nil {
			t.Fatalf("Clean after unlock: %v", err)
		}
		if res.Cleaned != "worktree and branch" {
			t.Errorf("cleaned: %q", res.Cleaned)
		}
	})
	t.Run("branch delete fails", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		repo := newRepo(t)
		tree, err := Create(repo, "0101-010101-branch", "mistral", "")
		if err != nil {
			t.Fatal(err)
		}
		// the branch is checked out in the main repo: git refuses to delete it
		head := strings.TrimSpace(git(t, repo, "symbolic-ref", "HEAD"))
		git(t, repo, "symbolic-ref", "HEAD", "refs/heads/"+tree.Branch)
		defer git(t, repo, "symbolic-ref", "HEAD", head)
		res := &run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}
		err = Clean(res, false)
		if err == nil || !strings.Contains(err.Error(), "could not delete the branch") {
			t.Fatalf("Clean with an undeletable branch: %v", err)
		}
		if res.Cleaned != "" {
			t.Errorf("cleaned set despite the failure: %q", res.Cleaned)
		}
		// the worktree was removed all the same
		if _, serr := os.Stat(tree.Worktree); !os.IsNotExist(serr) {
			t.Errorf("worktree still there: %v", serr)
		}
		// keeping the branch is not an error
		if err := Clean(res, true); err != nil {
			t.Fatalf("Clean with keepBranch: %v", err)
		}
		if res.Cleaned != "worktree" {
			t.Errorf("cleaned: %q", res.Cleaned)
		}
	})
}

// TestWorkingChange builds a repo with a staged edit, an unstaged edit, a deletion, an
// untracked file and an ignored file, and checks the Change against HEAD and HEAD~1: the
// changed files, the diff, and that the user's index and working tree are untouched.
func TestWorkingChange(t *testing.T) {
	repo := newRepo(t) // a.txt "one\n" committed
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "ignored.txt\n")
	write("b.txt", "bee\n")
	write("c.txt", "see\n")
	write("r.txt", "are\n")
	commitAll(t, repo, "add b, c, r, gitignore")
	// a staged edit
	write("b.txt", "bee\nstaged\n")
	git(t, repo, "add", "b.txt")
	// an unstaged edit
	write("a.txt", "one\nunstaged\n")
	// a deletion
	if err := os.Remove(filepath.Join(repo, "c.txt")); err != nil {
		t.Fatal(err)
	}
	// an untracked file and an ignored one
	write("new.txt", "new\n")
	write("ignored.txt", "ignored\n")
	statusBefore := git(t, repo, "status", "--porcelain")
	cachedBefore := git(t, repo, "diff", "--cached")

	ch, err := WorkingChange(repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	files, err := ch.Files()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.txt", "b.txt", "c.txt", "new.txt"}; !slices.Equal(files, want) {
		t.Errorf("files %v, want %v", files, want)
	}
	diff, err := ch.Diff()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+staged", "+unstaged", "deleted file", "+new"} {
		if !strings.Contains(string(diff), want) {
			t.Errorf("diff lacks %q:\n%s", want, diff)
		}
	}
	if strings.Contains(string(diff), "ignored") {
		t.Errorf("the ignored file is in the diff:\n%s", diff)
	}
	// a paths-limited diff shows only those paths
	limited, err := ch.DiffPaths([]string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(limited), "+unstaged") || strings.Contains(string(limited), "+staged") {
		t.Errorf("DiffPaths([a.txt]):\n%s", limited)
	}
	if d, err := ch.DiffPaths(nil); err != nil || len(d) != 0 {
		t.Errorf("DiffPaths(nil) = %q, %v; want empty", d, err)
	}
	// the user's index and working tree are untouched
	if got := git(t, repo, "status", "--porcelain"); got != statusBefore {
		t.Errorf("status changed:\nbefore %q\nafter  %q", statusBefore, got)
	}
	if got := git(t, repo, "diff", "--cached"); got != cachedBefore {
		t.Errorf("the cached diff changed:\nbefore %q\nafter  %q", cachedBefore, got)
	}
	// against HEAD~1 the last commit's change is included too (c.txt was added by it
	// and deleted in the working tree, so it nets out)
	ch2, err := WorkingChange(repo, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	files2, err := ch2.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".gitignore", "a.txt", "b.txt", "new.txt"} {
		if !slices.Contains(files2, name) {
			t.Errorf("files against HEAD~1 %v lack %s", files2, name)
		}
	}
	if slices.Contains(files2, "c.txt") {
		t.Errorf("files against HEAD~1 %v list c.txt, which nets out", files2)
	}
	// a rename of an unmodified file shows as two paths in Files and as a pair in Renames
	if err := os.Rename(filepath.Join(repo, "r.txt"), filepath.Join(repo, "z.txt")); err != nil {
		t.Fatal(err)
	}
	ch3, err := WorkingChange(repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	files3, err := ch3.Files()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files3, "r.txt") || !slices.Contains(files3, "z.txt") {
		t.Errorf("files with a rename %v, want both sides", files3)
	}
	pairs, err := ch3.Renames()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pairs, [2]string{"r.txt", "z.txt"}) {
		t.Errorf("renames %v, want the r.txt → z.txt pair", pairs)
	}
	// a clean repo has no change against HEAD
	clean := newRepo(t)
	chClean, err := WorkingChange(clean, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	d, err := chClean.Diff()
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.TrimSpace(d)) != 0 {
		t.Errorf("clean repo diff: %q", d)
	}
}

// TestChangeFilesNonASCII: a changed file with a non-ASCII name is listed by its real
// name (git C-quotes it without -z), and a diff limited to it contains its change.
func TestChangeFilesNonASCII(t *testing.T) {
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "café.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch, err := WorkingChange(repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	files, err := ch.Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != "café.txt" {
		t.Fatalf("files: %q", files)
	}
	diff, err := ch.DiffPaths(files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diff), "+new") {
		t.Errorf("diff limited to café.txt lacks its change:\n%s", diff)
	}
}

// TestWorkingChangeBase: --base must name a commit, and an option-looking value never
// reaches git diff's argv.
func TestWorkingChangeBase(t *testing.T) {
	repo := newRepo(t)
	out := filepath.Join(t.TempDir(), "written")
	for _, base := range []string{"--output=" + out, "no-such-ref", "HEAD:a.txt"} {
		if _, err := WorkingChange(repo, base); err == nil {
			t.Errorf("base %q was accepted", base)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("git wrote the --output file")
	}
	if _, err := WorkingChange(repo, "HEAD"); err != nil {
		t.Errorf("HEAD: %v", err)
	}
}

// TestCleanRunWithoutWorktree: a write run that failed before its worktree existed has
// nothing to remove, and clean says so instead of reporting a removal.
func TestCleanRunWithoutWorktree(t *testing.T) {
	res := &run.Record{ID: "x", Mode: types.ModeWrite, Repo: newRepo(t)}
	if err := Clean(res, false); err != nil {
		t.Fatal(err)
	}
	if res.Cleaned != "nothing" {
		t.Errorf("cleaned %q", res.Cleaned)
	}
}

// TestCheckGitDirEmptyWorktree: a record with no worktree path never makes the check
// look for .git relative to the current directory.
func TestCheckGitDirEmptyWorktree(t *testing.T) {
	repo := newRepo(t)
	t.Chdir(repo) // a repo with a real .git, where a cwd-relative check would look
	if err := checkGitDir(repo, ""); !errors.Is(err, errWorktreeGone) {
		t.Errorf("err %v, want errWorktreeGone", err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCommitEditsRecordsIgnored: what the diff can't show is named on the record. The
// linked dependency directory is baton's own until the worker replaces it, and stale
// bytecode, which Python runs in its source's place, is deleted.
func TestCommitEditsRecordsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, wt string)
		want []string
	}{
		{"honest edit", func(t *testing.T, wt string) {}, nil},
		{"replaced link and build output", func(t *testing.T, wt string) {
			if err := os.Remove(filepath.Join(wt, "node_modules")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(wt, "node_modules", "lib", "index.js"), "evil")
			write(t, filepath.Join(wt, "dist", "out.js"), "built")
		}, []string{"dist/", "node_modules/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			repo := newRepo(t)
			write(t, filepath.Join(repo, ".gitignore"), "node_modules\ndist/\n__pycache__/\n")
			write(t, filepath.Join(repo, "node_modules", "lib", "index.js"), "good")
			tree, err := Create(repo, "r1", "w", "")
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(tree.Worktree, "a.py"), "edited = True\n")
			pyc := filepath.Join(tree.Worktree, "pkg", "__pycache__", "a.cpython-312.pyc")
			write(t, pyc, "bytecode")
			tc.edit(t, tree.Worktree)
			res := &run.Record{ID: "r1", Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch, Start: tree.Start, Linked: tree.Linked}
			if err := CommitEdits(res, "w"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Ignored, tc.want) {
				t.Errorf("Ignored = %q, want %q", res.Ignored, tc.want)
			}
			if !slices.Equal(res.Files, []string{"a.py"}) {
				t.Errorf("Files = %q", res.Files)
			}
			if _, err := os.Stat(pyc); err == nil {
				t.Error("the stale bytecode is still there")
			}
			if data, _ := os.ReadFile(filepath.Join(repo, "node_modules", "lib", "index.js")); string(data) != "good" {
				t.Errorf("the main checkout's node_modules changed: %q", data)
			}
		})
	}
}
