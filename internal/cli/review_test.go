package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/worktree"
)

// setupReview points the state, config and home dirs at temp dirs, configures two
// workers — mistral (vibe) first, then claude (claude) — both played by the test binary
// (each worker's command is a symlink named after its CLI, so TestMain tells them
// apart), and replaces the sandbox with a pass-through. It returns the state dir and a
// fresh repo.
func setupReview(t *testing.T) (stateDir, repo string) {
	t.Helper()
	stateDir = t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	cfgDir := filepath.Join(configHome, "baton")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toml := fmt.Sprintf("[[worker]]\nname = \"mistral\"\ncli = \"vibe\"\ncommand = %q\nparallel = 2\n\n[[worker]]\nname = \"claude\"\ncli = \"claude\"\ncommand = %q\nparallel = 2\n",
		fakeCLICommand(t, "vibe"), fakeCLICommand(t, "claude"))
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		env := os.Environ()
		for k, v := range needs.Env {
			env = append(env, k+"="+v)
		}
		return argv, env, func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old })
	return stateDir, newRepo(t)
}

// runIDs returns the ids of the runs under the state dir.
func runIDs(t *testing.T, stateDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stateDir, "baton", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.Name())
	}
	return ids
}

// commitAll commits everything in repo and returns the new HEAD.
func commitAll(t *testing.T, repo, msg string) string {
	t.Helper()
	gitCmd(t, repo, "add", "-A")
	gitCmd(t, repo, "-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", msg)
	return strings.TrimSpace(gitCmd(t, repo, "rev-parse", "HEAD"))
}

func TestPickReviewer(t *testing.T) {
	// the default pick now reads cooldown state: keep it away from the real state dir
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := config.Config{Workers: []config.Worker{
		{Name: "local", CLI: "vibe"},
		{Name: "mistral", CLI: "vibe"},
		{Name: "claude", CLI: "claude"},
	}}
	// a different cli is preferred over config order: not local (the first worker), claude
	w, err := pickReviewer(cfg, "mistral", "vibe", "")
	if err != nil || w.Name != "claude" {
		t.Errorf("different cli: %v, %v", w, err)
	}
	// same cli everywhere: fall back to the first worker with a different name
	sameCLI := config.Config{Workers: []config.Worker{
		{Name: "local", CLI: "vibe"},
		{Name: "mistral", CLI: "vibe"},
	}}
	w, err = pickReviewer(sameCLI, "local", "vibe", "")
	if err != nil || w.Name != "mistral" {
		t.Errorf("same-cli fallback: %v, %v", w, err)
	}
	// a single worker cannot review
	one := config.Config{Workers: []config.Worker{{Name: "mistral", CLI: "vibe"}}}
	if _, err := pickReviewer(one, "mistral", "vibe", ""); err == nil || !strings.Contains(err.Error(), "second worker") {
		t.Errorf("single worker: %v", err)
	}
	// --by is honoured, even for a worker with the author's cli
	w, err = pickReviewer(cfg, "mistral", "vibe", "local")
	if err != nil || w.Name != "local" {
		t.Errorf("--by: %v, %v", w, err)
	}
	if _, err := pickReviewer(cfg, "mistral", "vibe", "nope"); err == nil {
		t.Error("--by an unknown worker: no error")
	}
}

func TestPickReviewerWarnsOnAuthor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := config.Config{Workers: []config.Worker{
		{Name: "mistral", CLI: "vibe"},
		{Name: "claude", CLI: "claude"},
	}}
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	got, err := pickReviewer(cfg, "mistral", "vibe", "mistral")
	w.Close()
	os.Stderr = old
	if err != nil || got.Name != "mistral" {
		t.Fatalf("--by the author: %v, %v", got, err)
	}
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "warning") {
		t.Errorf("no warning on stderr: %q", out)
	}
}

func TestParseVerdict(t *testing.T) {
	for _, c := range []struct {
		report string
		want   types.Verdict
	}{
		{"looks good\nVERDICT: ship", types.VerdictShip},
		{"VERDICT: fix-first", types.VerdictFixFirst},
		{"VERDICT: fix first", types.VerdictFixFirst},
		{"VERDICT: rethink", types.VerdictRethink},
		{"VERDICT: SHIP", types.VerdictShip},
		{"**VERDICT: ship**", types.VerdictShip},
		{"**VERDICT: fix-first**", types.VerdictFixFirst},
		{"VERDICT: ship.", types.VerdictShip},
		{"VERDICT: fix-first.", types.VerdictFixFirst},
		{"**VERDICT: ship**.", types.VerdictShip},
		{"VERDICT: shipit", types.VerdictUnknown},
		{"VERDICT: ship shape", types.VerdictUnknown},
		{"VERDICT: rethink\n\non reflection, not so bad\nVERDICT: ship", types.VerdictShip}, // the last one wins
		{"no verdict line", types.VerdictUnknown},
		{"STATUS: done", types.VerdictUnknown},
		{"", types.VerdictUnknown},
	} {
		if got := parseVerdict(c.report); got != c.want {
			t.Errorf("parseVerdict(%q) = %q, want %q", c.report, got, c.want)
		}
	}
}

// reviewAuthor builds the author record of a write run over repo's last two commits.
// The record's worktree is a genuine linked worktree, as `baton write` creates it: the
// diff commands validate the worktree's .git file, so a record pointing at the main
// checkout (whose .git is a directory) is refused.
func reviewAuthor(t *testing.T, repo string, files ...string) *run.Record {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	start := strings.TrimSpace(gitCmd(t, repo, "rev-parse", "HEAD~1"))
	commit := strings.TrimSpace(gitCmd(t, repo, "rev-parse", "HEAD"))
	tree, err := worktree.Create(repo, "0101-010101-review", "mistral", commit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		worktree.Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	})
	return &run.Record{
		ID: "0101-010101-task", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch,
		Start: start, Commit: commit,
		Files: files,
	}
}

func TestBuildReviewPromptInlinesDiff(t *testing.T) {
	repo := newRepo(t)
	writeFile(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	writeFile(t, filepath.Join(repo, "b.txt"), "new file\n")
	commitAll(t, repo, "change")
	author := reviewAuthor(t, repo, "a.txt", "b.txt")
	prompt, err := buildReviewPrompt(author, "# Add a feature\nImplement it.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"You are reviewing a change another AI coding agent made",
		"# Add a feature",
		"+two",
		"+new file",
		"VERDICT: ship",
		"git diff " + author.Start + " " + author.Commit,
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
}

func TestBuildReviewPromptLeavesOutSecrets(t *testing.T) {
	repo := newRepo(t)
	writeFile(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	writeFile(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	writeFile(t, filepath.Join(repo, "prod.key"), "key material\n")
	commitAll(t, repo, "change")
	author := reviewAuthor(t, repo, ".env", "a.txt", "prod.key")
	prompt, err := buildReviewPrompt(author, "task\n")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "SECRET=1") || strings.Contains(prompt, "key material") {
		t.Errorf("prompt leaks a secret file's diff:\n%s", prompt)
	}
	if !strings.Contains(prompt, "+two") {
		t.Errorf("prompt lacks the non-secret change:\n%s", prompt)
	}
	// the left-out files are named
	for _, name := range []string{".env", "prod.key"} {
		if !strings.Contains(prompt, name) {
			t.Errorf("prompt doesn't name the left-out file %s:\n%s", name, prompt)
		}
	}
}

// TestBuildReviewPromptExcludesRenamedSecret is robustness C1 item 7's prompt half: with
// the changed-file list built without rename detection, a .env renamed to config.txt
// shows up as .env and is left out of the review prompt by path, instead of vanishing
// into a rename pair that the secret filter never sees.
func TestBuildReviewPromptExcludesRenamedSecret(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newRepo(t)
	writeFile(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	commitAll(t, repo, "add .env")
	tree, err := worktree.Create(repo, "0101-010101-renamesecret", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		worktree.Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	})
	// the worker renames .env to config.txt
	gitCmd(t, tree.Worktree, "mv", ".env", "config.txt")
	author := &run.Record{
		ID: "0101-010101-renamesecret", Mode: types.ModeWrite, Worker: "mistral",
		Repo: repo, Branch: tree.Branch, Worktree: tree.Worktree,
		Title: "test", Start: tree.Start, Rounds: 1,
	}
	if err := worktree.CommitEdits(author, "mistral"); err != nil {
		t.Fatal(err)
	}
	prompt, err := buildReviewPrompt(author, "task\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "renamed to or from them): .env, config.txt") &&
		!strings.Contains(prompt, "renamed to or from them): config.txt, .env") {
		t.Errorf("prompt doesn't name .env and config.txt as left out:\n%s", prompt)
	}
	// the content must not come in under the new name either
	if strings.Contains(prompt, "SECRET=1") {
		t.Errorf("the renamed secret's content is in the prompt:\n%s", prompt)
	}
}

func TestBuildReviewPromptSkipsLargeDiff(t *testing.T) {
	old := maxInlineDiff
	maxInlineDiff = 10
	t.Cleanup(func() { maxInlineDiff = old })
	repo := newRepo(t)
	writeFile(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	commitAll(t, repo, "change")
	author := reviewAuthor(t, repo, "a.txt")
	prompt, err := buildReviewPrompt(author, "task\n")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "+two") {
		t.Errorf("the large diff was inlined:\n%s", prompt)
	}
	for _, want := range []string{"too large to inline", "git diff " + author.Start + " " + author.Commit, author.Worktree} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
}

func TestReviewErrors(t *testing.T) {
	cfg := config.Config{Workers: []config.Worker{
		{Name: "mistral", CLI: "vibe"},
		{Name: "claude", CLI: "claude"},
	}}
	// not a write run
	if _, _, err := runReview(cfg, &run.Record{ID: "x", Mode: types.ModeExplore}, ""); err == nil || !strings.Contains(err.Error(), "only a write run") {
		t.Errorf("explore run: %v", err)
	}
	// already applied
	if _, _, err := runReview(cfg, &run.Record{ID: "x", Mode: types.ModeWrite, Applied: 1}, ""); err == nil || !strings.Contains(err.Error(), "applied") {
		t.Errorf("applied run: %v", err)
	}
	// worktree gone
	gone := filepath.Join(t.TempDir(), "gone")
	if _, _, err := runReview(cfg, &run.Record{ID: "x", Mode: types.ModeWrite, Worktree: gone}, ""); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("missing worktree: %v", err)
	}
	// no changes: the worktree's HEAD is the run's start
	repo := newRepo(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	tree, err := worktree.Create(repo, "0101-010101-nochanges", "mistral", "")
	if err != nil {
		t.Fatal(err)
	}
	defer worktree.Clean(&run.Record{Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch}, false)
	author := &run.Record{ID: "x", Mode: types.ModeWrite, Worker: "mistral", Repo: repo, Worktree: tree.Worktree, Branch: tree.Branch, Start: tree.Start, Title: "t"}
	if _, _, err := runReview(cfg, author, ""); err == nil || !strings.Contains(err.Error(), "no changes") {
		t.Errorf("no changes: %v", err)
	}
}

func TestReviewEndToEnd(t *testing.T) {
	state, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "ship")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	stdout, stderr, code := runMain(t, "write", "--task", task, "--repo", repo)
	if code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	// the automatic reviewer is claude: the first worker with a different cli
	stdout, stderr, code = runMain(t, "review", authorID)
	if code != 0 {
		t.Fatalf("review: code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{
		`"mode": "review"`, `"worker": "claude"`, `"status": "unknown"`,
		`"of": "` + authorID + `"`, `"verdict": "ship"`,
		"--- claude's report ---", "VERDICT: ship",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("review stdout lacks %q:\n%s", want, stdout)
		}
	}
	ids := runIDs(t, state)
	if len(ids) != 2 {
		t.Fatalf("runs: %v", ids)
	}
	var reviewID string
	for _, id := range ids {
		if id != authorID {
			reviewID = id
		}
	}
	res := loadResult(t, state, reviewID)
	if res["mode"] != "review" || res["of"] != authorID || res["verdict"] != "ship" || res["worker"] != "claude" {
		t.Errorf("review result: %v", res)
	}
	// the author's record lists the review
	author := loadResult(t, state, authorID)
	reviews, ok := author["reviews"].([]any)
	if !ok || len(reviews) != 1 {
		t.Fatalf("author reviews: %v", author["reviews"])
	}
	rev := reviews[0].(map[string]any)
	if rev["id"] != reviewID || rev["by"] != "claude" || rev["verdict"] != "ship" {
		t.Errorf("review entry: %v", rev)
	}
	// the reviewer got the preamble, the task and the diff, read-only
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"You are reviewing a change another AI coding agent made", "# Add a feature", "fake-work.txt"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("review prompt lacks %q:\n%s", want, prompt)
		}
	}
	argvData, err := os.ReadFile(filepath.Join(logDir, "argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(argvData, &argv); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-p", "--disallowedTools", "Edit,Write,NotebookEdit"} {
		if !slices.Contains(argv, want) {
			t.Errorf("review argv lacks %q: %q", want, argv)
		}
	}
	// list shows the review run with the verdict in the status column
	stdout, _, code = runMain(t, "list")
	if code != 0 {
		t.Fatalf("list: code %d", code)
	}
	var reviewLine string
	for _, l := range strings.Split(stdout, "\n") {
		if strings.Contains(l, reviewID) {
			reviewLine = l
		}
	}
	if !strings.Contains(reviewLine, "ship") {
		t.Errorf("list line for the review run lacks the verdict: %q", reviewLine)
	}
	// show on the write run lists its reviews after the report
	stdout, _, code = runMain(t, "show", authorID)
	if code != 0 || !strings.Contains(stdout, reviewID+" by claude: ship") {
		t.Errorf("show: code %d\n%s", code, stdout)
	}
}

func TestWriteReviewEndToEnd(t *testing.T) {
	state, repo := setupReview(t)
	t.Setenv("BATON_FAKE_VERDICT", "fix-first")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	stdout, stderr, code := runMain(t, "write", "--task", task, "--repo", repo, "--review")
	if code != 0 {
		t.Fatalf("write --review: code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"mode": "write"`, "--- review by claude: fix-first ---", "VERDICT: fix-first", "Next: review with"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// the Next line comes last, after the review
	if strings.Index(stdout, "Next:") < strings.Index(stdout, "--- review by") {
		t.Errorf("the Next line is not last:\n%s", stdout)
	}
	ids := runIDs(t, state)
	if len(ids) != 2 {
		t.Fatalf("runs: %v", ids)
	}
	var authorID, reviewID string
	for _, id := range ids {
		if loadResult(t, state, id)["mode"] == "write" {
			authorID = id
		} else {
			reviewID = id
		}
	}
	res := loadResult(t, state, reviewID)
	if res["of"] != authorID || res["verdict"] != "fix-first" {
		t.Errorf("review result: %v", res)
	}
	author := loadResult(t, state, authorID)
	reviews, ok := author["reviews"].([]any)
	if !ok || len(reviews) != 1 || reviews[0].(map[string]any)["verdict"] != "fix-first" {
		t.Errorf("author reviews: %v", author["reviews"])
	}
}

func TestReviewByFlag(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	// --by after the ID still parses; naming the author warns but runs
	stdout, stderr, code := runMain(t, "review", authorID, "--by", "mistral")
	if code != 0 {
		t.Fatalf("review --by mistral: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, "warning") {
		t.Errorf("no warning for --by the author: %q", stderr)
	}
	// the mistral reviewer is the vibe fake: no VERDICT line, so the verdict is unknown
	for _, want := range []string{`"worker": "mistral"`, `"verdict": "unknown"`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// --by before the ID parses too
	stdout, stderr, code = runMain(t, "review", "--by", "claude", authorID)
	if code != 0 {
		t.Fatalf("review --by claude: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"worker": "claude"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
}

func TestReviewUsageErrors(t *testing.T) {
	setupReview(t)
	// no run ID
	if _, _, code := runMain(t, "review"); code != 2 {
		t.Errorf("review with no ID: code %d", code)
	}
	// an unknown run
	_, stderr, code := runMain(t, "review", "nope")
	if code != 1 || !strings.Contains(stderr, `no run "nope"`) {
		t.Errorf("review of an unknown run: code %d, stderr %s", code, stderr)
	}
	// --by without --review on write
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# T\nDo it.\n")
	_, stderr, code = runMain(t, "write", "--task", task, "--repo", t.TempDir(), "--by", "claude")
	if code != 2 || !strings.Contains(stderr, "--by needs --review") {
		t.Errorf("write --by without --review: code %d, stderr %s", code, stderr)
	}
}

func TestReviewCleanedRunErrors(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	if _, stderr, code := runMain(t, "clean", authorID); code != 0 {
		t.Fatalf("clean: code %d, stderr %s", code, stderr)
	}
	_, stderr, code := runMain(t, "review", authorID)
	if code == 0 || !strings.Contains(stderr, "cleaned") {
		t.Errorf("review of a cleaned run: code %d, stderr %s", code, stderr)
	}
	// no review run was created
	if ids := runIDs(t, state); len(ids) != 1 {
		t.Errorf("runs after the failed review: %v", ids)
	}
}

func TestReviewOptOut(t *testing.T) {
	state, repo := setupReview(t)
	gitCmd(t, repo, "config", "baton.claude", "false")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	_, stderr, code := runMain(t, "review", authorID)
	if code == 0 || !strings.Contains(stderr, "opted out") {
		t.Errorf("review with an opted-out reviewer: code %d, stderr %s", code, stderr)
	}
}

// TestWriteReviewNoReviewer is milestone 4a fix 4: write --review with no possible
// reviewer (one worker only, and no --by) fails before the write starts, not after the
// write has been done and saved.
func TestWriteReviewNoReviewer(t *testing.T) {
	state := setup(t) // one worker only
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	_, stderr, code := runMain(t, "write", "--task", task, "--repo", repo, "--review")
	if code == 0 || !strings.Contains(stderr, "second worker") {
		t.Errorf("write --review with no reviewer: code %d, stderr %s", code, stderr)
	}
	// nothing was started: no run, no worktree, no branch
	if ids := runIDs(t, state); len(ids) != 0 {
		t.Errorf("runs created despite the missing reviewer: %v", ids)
	}
	if out := gitCmd(t, repo, "branch", "--list", "baton/*"); strings.TrimSpace(out) != "" {
		t.Errorf("branch created despite the missing reviewer: %q", out)
	}
	if out := gitCmd(t, repo, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Errorf("worktree created despite the missing reviewer:\n%s", out)
	}
}

// TestReviewSavesAuthorBeforeReviewer is robustness C1 item 2: runReview saves the
// author's record right after CommitEdits, before the reviewer runs, so a review that
// fails leaves the record with the commit CommitEdits just made, not the stale one.
func TestReviewSavesAuthorBeforeReviewer(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	wt := loadResult(t, state, authorID)["worktree"].(string)
	// an edit made in the worktree since the run: the review commits it
	writeFile(t, filepath.Join(wt, "late.txt"), "edited after the run\n")
	breakSandbox(t)
	if _, _, code := runMain(t, "review", authorID); code == 0 {
		t.Fatal("expected the review to fail")
	}
	head := strings.TrimSpace(gitCmd(t, wt, "rev-parse", "HEAD"))
	saved := loadResult(t, state, authorID)
	if saved["commit"] != head {
		t.Errorf("author record commit %v, want the worktree HEAD %s", saved["commit"], head)
	}
	found := false
	for _, f := range saved["files"].([]any) {
		if f == "late.txt" {
			found = true
		}
	}
	if !found {
		t.Errorf("author record files %v lack late.txt", saved["files"])
	}
}

// TestLiveReviewHasRecord is robustness B item 6 for review: the review run saves an
// initial result.json (no status yet) right after claiming the id, so a review that is
// still running has a record.
func TestLiveReviewHasRecord(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	// arm the blocking sandbox only now, so the write above ran normally
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		enterOnce.Do(func() { close(entered) })
		<-release
		return argv, os.Environ(), func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old; releaseFn() })
	done := make(chan int, 1)
	go func() {
		_, _, code := runMain(t, "review", authorID)
		done <- code
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the review never reached the sandbox")
	}
	// the review is claimed and under way: its record exists, with no status yet
	var reviewID string
	for _, id := range runIDs(t, state) {
		if id != authorID {
			reviewID = id
		}
	}
	if reviewID == "" {
		t.Fatal("no review run claimed")
	}
	res := loadResult(t, state, reviewID)
	if res["mode"] != "review" || res["of"] != authorID {
		t.Errorf("result: %v", res)
	}
	if _, ok := res["status"]; ok {
		t.Errorf("the live review's record already has a status: %v", res)
	}
	releaseFn()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("review: code %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the review never finished")
	}
}

// TestPreamblesForbidDelegation: every worker prompt tells the worker to do the work
// itself, so a user's own instructions to delegate (say, a CLAUDE.md rule to hand work to
// another agent) don't send a worker's task on to yet another agent.
func TestPreamblesForbidDelegation(t *testing.T) {
	for name, p := range map[string]string{
		"explore": explorePreamble, "write": writePreamble,
		"review": reviewPreamble, "challenge": challengePreamble,
	} {
		if !strings.Contains(p, "don't hand it to another agent CLI") {
			t.Errorf("%s preamble lacks the do-it-yourself rule", name)
		}
	}
}

func TestProbeOKRE(t *testing.T) {
	for report, want := range map[string]bool{"OK": true, "ok.": true, "Done: OK\nSTATUS: done": true,
		"look at this": false, "broken": false, "took 3s": false} {
		if got := probeOKRE.MatchString(report); got != want {
			t.Errorf("probeOKRE(%q) = %v, want %v", report, got, want)
		}
	}
}

// TestStrayArgumentsAreUsageErrors: explore, write and challenge take only flags; a
// trailing word is a usage error instead of being silently dropped.
func TestStrayArgumentsAreUsageErrors(t *testing.T) {
	setup(t)
	task := filepath.Join(t.TempDir(), "T.md")
	writeFile(t, task, "# T\n")
	for _, args := range [][]string{
		{"explore", "--task", task, "junk"},
		{"write", "--task", task, "--repo", t.TempDir(), "junk"},
		{"challenge", "--task", task, "junk"},
	} {
		_, stderr, code := runMain(t, args...)
		if code != 2 || !strings.Contains(stderr, `unexpected argument "junk"`) {
			t.Errorf("%v: code %d, stderr %s", args, code, stderr)
		}
	}
}

// TestReviewChangesNoCommits: review --changes in a repo with no commits says so.
func TestReviewChangesNoCommits(t *testing.T) {
	setup(t)
	repo := t.TempDir()
	gitCmd(t, repo, "init", "-q")
	writeFile(t, filepath.Join(repo, "a.txt"), "x\n")
	_, stderr, code := runMain(t, "review", "--changes", "--repo", repo)
	if code == 0 || !strings.Contains(stderr, "has no commits yet") {
		t.Errorf("code %d, stderr %s", code, stderr)
	}
}

// TestContinueRejectsRepoBaseID: --repo, --base and --id don't go with --continue.
func TestContinueRejectsRepoBaseID(t *testing.T) {
	setup(t)
	task := filepath.Join(t.TempDir(), "T.md")
	writeFile(t, task, "# T\n")
	for _, extra := range [][]string{{"--repo", "."}, {"--base", "HEAD"}, {"--id", "x"}} {
		args := append([]string{"write", "--continue", "someid", "--task", task}, extra...)
		_, stderr, code := runMain(t, args...)
		if code != 2 || !strings.Contains(stderr, extra[0]+" does not go with --continue") {
			t.Errorf("%v: code %d, stderr %s", extra, code, stderr)
		}
	}
}
