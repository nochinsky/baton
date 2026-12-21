package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/worktree"
)

// setupChangesRepo puts a staged edit, an unstaged edit, a deletion and an untracked
// file into repo (on top of newRepo's one committed file) and returns the porcelain
// status and the cached diff to compare against after a review.
func setupChangesRepo(t *testing.T, repo string) (statusBefore, cachedBefore string) {
	t.Helper()
	writeFile(t, filepath.Join(repo, "b.txt"), "bee\n")
	writeFile(t, filepath.Join(repo, "c.txt"), "see\n")
	commitAll(t, repo, "add b and c")
	// a staged edit
	writeFile(t, filepath.Join(repo, "b.txt"), "bee\nstaged edit\n")
	gitCmd(t, repo, "add", "b.txt")
	// an unstaged edit
	writeFile(t, filepath.Join(repo, "c.txt"), "see\nunstaged edit\n")
	// a deletion
	if err := os.Remove(filepath.Join(repo, "a.txt")); err != nil {
		t.Fatal(err)
	}
	// an untracked file
	writeFile(t, filepath.Join(repo, "new.txt"), "brand new\n")
	return gitCmd(t, repo, "status", "--porcelain"), gitCmd(t, repo, "diff", "--cached")
}

// reviewTop returns the directory a `review --changes --repo repo` runs in: the resolved
// top level of repo's work tree, as reviewChanges computes it.
func reviewTop(t *testing.T, repo string) string {
	t.Helper()
	resolved, err := resolvePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	top, err := worktree.Toplevel(resolved)
	if err != nil {
		t.Fatal(err)
	}
	return top
}

func TestReviewChangesEndToEnd(t *testing.T) {
	state, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	statusBefore, cachedBefore := setupChangesRepo(t, repo)
	stdout, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{
		`"mode": "review"`, `"worker": "claude"`, `"verdict": "ship"`,
		"--- claude's report ---", "VERDICT: ship",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// the user's index and working tree are unchanged
	if got := gitCmd(t, repo, "status", "--porcelain"); got != statusBefore {
		t.Errorf("status changed:\nbefore %q\nafter  %q", statusBefore, got)
	}
	if got := gitCmd(t, repo, "diff", "--cached"); got != cachedBefore {
		t.Errorf("the cached diff changed:\nbefore %q\nafter  %q", cachedBefore, got)
	}
	// the prompt has all four changes, and says the purpose was not given
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"You are reviewing a change another AI coding agent made",
		"+staged edit",          // the staged edit
		"+unstaged edit",        // the unstaged edit
		"deleted file",          // the deletion
		"-one",                  // the deleted file's content
		"new.txt", "+brand new", // the untracked file
		"The purpose of the change was not given; infer it from the diff.",
		"git diff HEAD", // the reviewer's own way to see the change
	} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	// the verdict is recorded, with the dir, the title and a "(no note)" task.md
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["mode"] != "review" || res["verdict"] != "ship" || res["worker"] != "claude" {
		t.Errorf("result: %v", res)
	}
	if res["dir"] != reviewTop(t, repo) {
		t.Errorf("dir %v, want %s", res["dir"], reviewTop(t, repo))
	}
	if res["title"] != "review of changes in "+filepath.Base(reviewTop(t, repo)) {
		t.Errorf("title %v", res["title"])
	}
	taskMD, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(taskMD) != "(no note)" {
		t.Errorf("task.md %q, want \"(no note)\"", taskMD)
	}
}

func TestReviewChangesLeavesOutSecretsAndIgnored(t *testing.T) {
	_, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	// the last commit adds .gitignore; its change shows only against HEAD~1
	writeFile(t, filepath.Join(repo, ".gitignore"), "ignored.txt\n")
	commitAll(t, repo, "add gitignore")
	// an ignored file: not part of the change at all
	writeFile(t, filepath.Join(repo, "ignored.txt"), "IGNORED CONTENT\n")
	// an untracked secret: left out by name, its content absent
	writeFile(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	// a visible untracked file
	writeFile(t, filepath.Join(repo, "visible.txt"), "visible change\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if strings.Contains(p, "IGNORED CONTENT") || strings.Contains(p, "ignored.txt") {
		t.Errorf("the ignored file is in the prompt:\n%s", p)
	}
	if strings.Contains(p, "SECRET=1") {
		t.Errorf("the secret's content is in the prompt:\n%s", p)
	}
	if !strings.Contains(p, "Left out of the diff") || !strings.Contains(p, ".env") {
		t.Errorf("the secret is not named as left out:\n%s", p)
	}
	if !strings.Contains(p, "+visible change") {
		t.Errorf("the visible change is missing:\n%s", p)
	}
	// the last commit is not part of the change against HEAD
	if strings.Contains(p, ".gitignore") {
		t.Errorf("the committed .gitignore is in the diff against HEAD:\n%s", p)
	}
	// --base HEAD~1 includes the last commit's change too
	_, stderr, code = runMain(t, "review", "--changes", "--repo", repo, "--base", "HEAD~1")
	if code != 0 {
		t.Fatalf("review --changes --base HEAD~1: code %d, stderr %s", code, stderr)
	}
	prompt, err = os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	p = string(prompt)
	if !strings.Contains(p, ".gitignore") || !strings.Contains(p, "+ignored.txt") {
		t.Errorf("--base HEAD~1 lacks the last commit's change:\n%s", p)
	}
	if !strings.Contains(p, "+visible change") {
		t.Errorf("--base HEAD~1 lacks the uncommitted change:\n%s", p)
	}
	if strings.Contains(p, "SECRET=1") || strings.Contains(p, "IGNORED CONTENT") {
		t.Errorf("--base HEAD~1 leaks a filtered file:\n%s", p)
	}
}

// TestReviewChangesRenamedSecret: a tracked file renamed to a secret-looking name shows
// as two paths in the changed-file list (rename detection off); both sides are left out
// of the inlined diff and named, and the content is absent.
func TestReviewChangesRenamedSecret(t *testing.T) {
	_, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	writeFile(t, filepath.Join(repo, "notes.txt"), "note content\n")
	commitAll(t, repo, "add notes")
	gitCmd(t, repo, "mv", "notes.txt", "notes.key")
	writeFile(t, filepath.Join(repo, "vis.txt"), "visible\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if strings.Contains(p, "note content") {
		t.Errorf("the renamed file's content is in the prompt:\n%s", p)
	}
	if !strings.Contains(p, "Left out of the diff") || !strings.Contains(p, "notes.txt") || !strings.Contains(p, "notes.key") {
		t.Errorf("both sides of the rename are not named as left out:\n%s", p)
	}
	if !strings.Contains(p, "+visible") {
		t.Errorf("the visible change is missing:\n%s", p)
	}
}

func TestReviewChangesSkipsLargeDiff(t *testing.T) {
	old := maxInlineDiff
	maxInlineDiff = 10
	t.Cleanup(func() { maxInlineDiff = old })
	_, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	writeFile(t, filepath.Join(repo, "x.txt"), "a change larger than ten bytes\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if strings.Contains(p, "+a change larger") {
		t.Errorf("the large diff was inlined:\n%s", p)
	}
	for _, want := range []string{"too large to inline", "git diff HEAD", "git status", reviewTop(t, repo)} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
}

// TestReviewChangesLargeDiffWithSecret: a diff too large to inline that holds a
// secret-looking file names it as one to leave alone, and the secret's content is not
// in the prompt.
func TestReviewChangesLargeDiffWithSecret(t *testing.T) {
	old := maxInlineDiff
	maxInlineDiff = 10
	t.Cleanup(func() { maxInlineDiff = old })
	_, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	writeFile(t, filepath.Join(repo, "x.txt"), "a change larger than ten bytes\n")
	writeFile(t, filepath.Join(repo, ".env"), "SECRET=hunter2\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if !strings.Contains(p, "too large to inline") || !strings.Contains(p, "Don't open, diff or quote them: .env") {
		t.Errorf("prompt doesn't name .env to leave alone:\n%s", p)
	}
	if strings.Contains(p, "hunter2") {
		t.Errorf("the secret is in the prompt:\n%s", p)
	}
}

func TestReviewChangesErrors(t *testing.T) {
	state, repo := setupReview(t)
	// no changes
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	want := "no changes to review in " + reviewTop(t, repo) + " (against HEAD)"
	if code != 1 || !strings.Contains(stderr, want) {
		t.Errorf("no changes: code %d, stderr %q, want it to contain %q", code, stderr, want)
	}
	// no run was created
	if ids := runIDs(t, state); len(ids) != 0 {
		t.Errorf("runs created despite the error: %v", ids)
	}
	// --changes with a run id is a usage error, on either side of the flags
	for _, args := range [][]string{
		{"review", "--changes", "0101-010101-x"},
		{"review", "0101-010101-x", "--changes"},
	} {
		if _, _, code := runMain(t, args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	// review with neither an id nor --changes is a usage error
	if _, _, code := runMain(t, "review"); code != 2 {
		t.Errorf("review with neither: code %d, want 2", code)
	}
	// --repo without --changes is a usage error, as the unknown flag was before
	if _, _, code := runMain(t, "review", "0101-010101-x", "--repo", repo); code != 2 {
		t.Errorf("--repo without --changes: code %d, want 2", code)
	}
	// --repo outside a git work tree is an error
	_, stderr, code = runMain(t, "review", "--changes", "--repo", t.TempDir())
	if code == 0 || !strings.Contains(stderr, "not a git repository") {
		t.Errorf("not a repo: code %d, stderr %q", code, stderr)
	}
}

func TestReviewChangesReviewer(t *testing.T) {
	_, repo := setupReview(t)
	writeFile(t, filepath.Join(repo, "x.txt"), "a change\n")
	// the lead is mistral (vibe, the first worker): the reviewer is claude, the first
	// worker with a different cli
	stdout, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"worker": "claude"`) {
		t.Errorf("the reviewer is not of another cli than the lead:\n%s", stdout)
	}
	// --by wins
	stdout, stderr, code = runMain(t, "review", "--changes", "--repo", repo, "--by", "mistral")
	if code != 0 {
		t.Fatalf("review --changes --by mistral: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"worker": "mistral"`) {
		t.Errorf("--by did not win:\n%s", stdout)
	}
	// with the config naming claude as the lead, the reviewer is mistral (vibe) instead
	cfgPath, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cfgPath, "lead = \"claude\"\n\n"+string(data))
	stdout, stderr, code = runMain(t, "review", "--changes", "--repo", repo)
	if code != 0 {
		t.Fatalf("review --changes with lead claude: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"worker": "mistral"`) {
		t.Errorf("the reviewer is not of another cli than the config's lead:\n%s", stdout)
	}
}

func TestReviewChangesTaskNote(t *testing.T) {
	state, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	writeFile(t, filepath.Join(repo, "x.txt"), "a change\n")
	note := filepath.Join(t.TempDir(), "NOTE.md")
	writeFile(t, note, "# Fix the crash\nThe nil check was missing.\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo, "--task", note)
	if code != 0 {
		t.Fatalf("review --changes --task: code %d, stderr %s", code, stderr)
	}
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "The nil check was missing.") {
		t.Errorf("the note's text is not in the prompt:\n%s", prompt)
	}
	if strings.Contains(string(prompt), "purpose was not given") {
		t.Errorf("the prompt says the purpose was not given despite --task:\n%s", prompt)
	}
	// task.md holds the note
	id := runID(t, state)
	taskMD, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(taskMD) != "# Fix the crash\nThe nil check was missing.\n" {
		t.Errorf("task.md %q", taskMD)
	}
}
