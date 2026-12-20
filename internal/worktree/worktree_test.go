package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/run"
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
		ID: "0101-010101-test", Mode: "write", Worker: "mistral",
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
	repo := newRepo(t)
	start := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "change")
	res := &run.Record{
		Worktree: repo,
		Start:    start,
		Commit:   strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")),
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
		ID: "0101-010101-conflict", Mode: "write", Worker: "mistral",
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
