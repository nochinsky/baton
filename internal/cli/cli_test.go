package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/version"
)

// fakeCLIs maps a CLI name to the function that plays it. Each fake_<cli>_test.go
// registers its own in init(), so adding an adapter means adding files only.
var fakeCLIs = map[string]func() int{}

// The test binary doubles as a fake worker CLI (the pattern hold's sandbox_test.go
// uses): TestMain plays the CLI whose name the process was started under. Tests point
// a worker's command at a symlink named after the CLI (fakeCLICommand), so the name
// arrives as argv[0]; BATON_FAKE_CLI names it directly. A BATON_FAKE_CLI value that is
// no registered CLI plays the generic fakeCLI (doctor's --version check).
func TestMain(m *testing.M) {
	if name := os.Getenv("BATON_FAKE_CLI"); name != "" {
		if f, ok := fakeCLIs[name]; ok {
			os.Exit(f())
		}
		os.Exit(fakeCLI(os.Args[1:]))
	}
	if f, ok := fakeCLIs[filepath.Base(os.Args[0])]; ok {
		os.Exit(f())
	}
	os.Exit(m.Run())
}

// fakeCLI plays any worker CLI for doctor: --version prints one line and exits 0.
func fakeCLI(args []string) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("fake-cli 1.0")
		return 0
	}
	return 2
}

// setup points the state, config and home dirs at temp dirs, configures one worker whose
// command is this test binary, and replaces the sandbox with a pass-through.
func setup(t *testing.T) string { return setupCLI(t, "mistral", "vibe") }

// setupCLI is setup for a worker named name whose cli is cli; the test binary plays that
// CLI, started under a symlink named after it.
func setupCLI(t *testing.T, name, cli string) (stateDir string) {
	return setupWorker(t, name, cli, 2, nil)
}

// setupWorker is setupCLI with a chosen parallel count and extra CLI args in the
// worker's config.
func setupWorker(t *testing.T, name, cli string, parallel int, args []string) (stateDir string) {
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
	toml := fmt.Sprintf("[[worker]]\nname = %q\ncli = %q\ncommand = %q\nparallel = %d\n", name, cli, fakeCLICommand(t, cli), parallel)
	if len(args) > 0 {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = strconv.Quote(a)
		}
		toml += "args = [" + strings.Join(quoted, ", ") + "]\n"
	}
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
	return stateDir
}

// fakeCLICommand returns the path of a symlink named cli that points at this test
// binary: a worker whose command is that path makes TestMain play fakeCLIs[cli].
func fakeCLICommand(t *testing.T, cli string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), cli)
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// runMain runs Main with args, capturing stdout and stderr.
func runMain(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	ro, wo, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	re, we, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wo, we
	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() { b, _ := io.ReadAll(ro); outCh <- string(b) }()
	go func() { b, _ := io.ReadAll(re); errCh <- string(b) }()
	code = Main(args)
	wo.Close()
	we.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	stdout = <-outCh
	stderr = <-errCh
	ro.Close()
	re.Close()
	return stdout, stderr, code
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	gitCmd(t, repo, "init", "-q")
	writeFile(t, filepath.Join(repo, "a.txt"), "one\n")
	gitCmd(t, repo, "add", "a.txt")
	gitCmd(t, repo, "-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "add a")
	return repo
}

// runID returns the single run's id under the state dir.
func runID(t *testing.T, stateDir string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stateDir, "baton", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("runs: %v", entries)
	}
	return entries[0].Name()
}

func loadResult(t *testing.T, stateDir, id string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "baton", "runs", id, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestExploreEndToEnd(t *testing.T) {
	state := setup(t)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore the code\nWhat does it do?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir, "--add-dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "mistral"`, "--- mistral's report ---", "fake report: investigated"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["mode"] != "explore" || res["status"] != "done" || res["worker"] != "mistral" {
		t.Errorf("result: %v", res)
	}
	usage, ok := res["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(10) || usage["stop_reason"] != "end_turn" {
		t.Errorf("usage: %v", res["usage"])
	}
	// the prompt is the preamble + the task
	prompt, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "prompt-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "You are a research worker for another AI agent (the coordinator)") ||
		!strings.HasSuffix(string(prompt), "# Explore the code\nWhat does it do?\n") {
		t.Errorf("prompt:\n%s", prompt)
	}
	// the fake saw the explore flags
	argvData, err := os.ReadFile(filepath.Join(logDir, "argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(argvData, &argv); err != nil {
		t.Fatal(err)
	}
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"--disabled-tools", "edit", "write_file", "--add-dir", resolvedDir, "--prompt-file", "--workdir", "--trust", "--output", "text", "--max-turns", "80"} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %q: %q", want, argv)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "runs", id, "report.md")); err != nil {
		t.Errorf("report.md: %v", err)
	}
}

func TestExploreClaudeEndToEnd(t *testing.T) {
	state := setupCLI(t, "claude", "claude")
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore the code\nWhat does it do?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir, "--add-dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "claude"`, "--- claude's report ---", "fake claude report: investigated"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	usage, ok := res["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(2+11787) || usage["cached_input_tokens"] != float64(11787) ||
		usage["output_tokens"] != float64(10) || usage["cost_usd"] != 0.00069 || usage["stop_reason"] != "completed" {
		t.Errorf("usage: %v", res["usage"])
	}
	// report.md holds the outcome's report, not the raw JSON stdout; stdout-1.log keeps
	// the raw stdout
	report, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(report), `"type"`) || !strings.Contains(string(report), "STATUS: done") {
		t.Errorf("report.md:\n%s", report)
	}
	raw, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "stdout-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"type":"result"`) {
		t.Errorf("stdout-1.log:\n%s", raw)
	}
	// the prompt went on stdin, not in an argv flag
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "You are a research worker for another AI agent (the coordinator)") {
		t.Errorf("prompt:\n%s", prompt)
	}
	argvData, err := os.ReadFile(filepath.Join(logDir, "argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(argvData, &argv); err != nil {
		t.Fatal(err)
	}
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"-p", "--output-format", "json", "--no-session-persistence", "--permission-mode", "bypassPermissions", "--max-turns", "80", "--disallowedTools", "Edit,Write,NotebookEdit", "--add-dir", resolvedDir} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %q: %q", want, argv)
		}
	}
	for _, bad := range []string{"--prompt-file", "--workdir", "--max-tokens", "--time-limit"} {
		if slices.Contains(argv, bad) {
			t.Errorf("argv has %q: %q", bad, argv)
		}
	}
}

func TestExploreFailedRun(t *testing.T) {
	state := setup(t)
	t.Setenv("BATON_FAKE_EXIT", "1")
	t.Setenv("BATON_FAKE_STATUS", "none")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, _, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("a failed run still completes the command: code %d", code)
	}
	if !strings.Contains(stdout, `"status": "failed"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"error": "fake error line 2 | fake error line 3 | fake error line 4 | fake error line 5 | fake error line 6"`) {
		t.Errorf("stdout lacks the stderr tail:\n%s", stdout)
	}
	res := loadResult(t, state, runID(t, state))
	if res["status"] != "failed" || res["exit"] != float64(1) {
		t.Errorf("result: %v", res)
	}
}

// TestWriteCommitFailureSavesFailed: when committing the worker's edits fails (here a
// tampered .git), the record is saved as failed, not left with no status, which would
// read as running forever.
func TestWriteCommitFailureSavesFailed(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Break git\nDo it.\n")
	t.Setenv("BATON_FAKE_BREAK_GIT", "1")
	_, stderr, code := runMain(t, "write", "--task", task, "--repo", repo)
	if code == 0 || !strings.Contains(stderr, ".git was changed") {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	res := loadResult(t, state, runID(t, state))
	if res["status"] != "failed" || !strings.Contains(fmt.Sprint(res["error"]), ".git was changed") {
		t.Errorf("record: %v", res)
	}
}

func TestWriteDiffApply(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	// uncommitted state the worktree must contain
	writeFile(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	writeFile(t, filepath.Join(repo, "b.txt"), "new file\n")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	stdout, stderr, code := runMain(t, "write", "--task", task, "--repo", repo)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"status": "done"`) || !strings.Contains(stdout, "Next: review with `baton diff") {
		t.Errorf("stdout:\n%s", stdout)
	}
	id := runID(t, state)
	wt := filepath.Join(state, "baton", "worktrees", id)
	// the worktree contains the uncommitted changes and the worker's edit
	if data, _ := os.ReadFile(filepath.Join(wt, "a.txt")); string(data) != "one\ntwo\n" {
		t.Errorf("worktree a.txt: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "b.txt")); string(data) != "new file\n" {
		t.Errorf("worktree b.txt: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "fake-work.txt")); string(data) != "written by the fake worker\n" {
		t.Errorf("worktree fake-work.txt: %q", data)
	}
	if msg := strings.TrimSpace(gitCmd(t, wt, "log", "--format=%s", "-1")); msg != "mistral: Add a feature" {
		t.Errorf("commit message %q", msg)
	}
	branch := "baton/mistral/" + id
	if out := gitCmd(t, repo, "branch", "--list", branch); !strings.Contains(out, branch) {
		t.Errorf("branch missing: %q", out)
	}
	// diff
	diffOut, _, code := runMain(t, "diff", id)
	if code != 0 || !strings.Contains(diffOut, "fake-work.txt") {
		t.Errorf("diff: code %d\n%s", code, diffOut)
	}
	// apply
	applyOut, stderr, code := runMain(t, "apply", id)
	if code != 0 {
		t.Fatalf("apply: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(applyOut, "Applied") || !strings.Contains(applyOut, "fake-work.txt") {
		t.Errorf("apply output:\n%s", applyOut)
	}
	// the file appears in the main repo, unstaged and uncommitted
	if data, _ := os.ReadFile(filepath.Join(repo, "fake-work.txt")); string(data) != "written by the fake worker\n" {
		t.Errorf("repo fake-work.txt: %q", data)
	}
	if out := gitCmd(t, repo, "status", "--porcelain"); !strings.Contains(out, "?? fake-work.txt") {
		t.Errorf("status:\n%s", out)
	}
	// the worktree and branch are removed
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("worktree still exists")
	}
	if out := gitCmd(t, repo, "branch", "--list", branch); strings.TrimSpace(out) != "" {
		t.Errorf("branch still exists: %q", out)
	}
	res := loadResult(t, state, id)
	if res["applied"] == nil || res["cleaned"] != "worktree and branch" {
		t.Errorf("result: %v", res)
	}
}

func TestWriteContinue(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	stdout, stderr, code := runMain(t, "write", "--continue", id, "--task", more)
	if code != 0 {
		t.Fatalf("continue: code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"status": "done"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	res := loadResult(t, state, id)
	if res["rounds"] != float64(2) {
		t.Errorf("rounds: %v", res["rounds"])
	}
	// task.md has the follow-up appended
	taskMD, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(taskMD), "Follow-up (round 2):") || !strings.Contains(string(taskMD), "Also add tests.") {
		t.Errorf("task.md:\n%s", taskMD)
	}
	// prompt-2.md carries the follow-up context
	p2, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "prompt-2.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(p2), "This is a follow-up round") || !strings.Contains(string(p2), "Your previous report:") {
		t.Errorf("prompt-2.md:\n%s", p2)
	}
	// the second commit says (round 2), and the fake appended a second line
	wt := filepath.Join(state, "baton", "worktrees", id)
	if msg := strings.TrimSpace(gitCmd(t, wt, "log", "--format=%s", "-1")); msg != "mistral: Add a feature (round 2)" {
		t.Errorf("commit message %q", msg)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "fake-work.txt")); string(data) != "written by the fake worker\nwritten by the fake worker\n" {
		t.Errorf("fake-work.txt: %q", data)
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "runs", id, "report-2.md")); err != nil {
		t.Errorf("report-2.md: %v", err)
	}
	// a cleaned run can't be continued
	if _, _, code := runMain(t, "clean", id); code != 0 {
		t.Fatal("clean failed")
	}
	_, stderr, code = runMain(t, "write", "--continue", id, "--task", more)
	if code == 0 || !strings.Contains(stderr, "can't be continued") {
		t.Errorf("continue after clean: code %d, stderr %s", code, stderr)
	}
}

func TestApplyConflict(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	before := loadResult(t, state, id)["commit"]
	// the lead fixed something by hand in the worktree
	writeFile(t, filepath.Join(state, "baton", "worktrees", id, "hand.txt"), "the lead's fix\n")
	// the repo grew a conflicting file since the run
	writeFile(t, filepath.Join(repo, "fake-work.txt"), "mine, not the worker's\n")
	_, stderr, code := runMain(t, "apply", id)
	if code == 0 {
		t.Fatal("apply should fail")
	}
	if !strings.Contains(stderr, "doesn't apply cleanly") {
		t.Errorf("stderr: %s", stderr)
	}
	// nothing changed
	if data, _ := os.ReadFile(filepath.Join(repo, "fake-work.txt")); string(data) != "mine, not the worker's\n" {
		t.Errorf("repo file changed: %q", data)
	}
	// the worktree is still there and the run is not marked applied
	if _, err := os.Stat(filepath.Join(state, "baton", "worktrees", id)); err != nil {
		t.Errorf("worktree gone: %v", err)
	}
	if res := loadResult(t, state, id); res["applied"] != nil {
		t.Errorf("applied set: %v", res)
	}
	// the record points at the commit holding the hand edit, not the stale one
	if res := loadResult(t, state, id); res["commit"] == before || !slices.Contains(res["files"].([]any), any("hand.txt")) {
		t.Errorf("record not updated after the failed apply: %v", res)
	}
}

func TestOptOut(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	gitCmd(t, repo, "config", "baton.mistral", "false")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Task\nDo it.\n")
	_, stderr, code := runMain(t, "write", "--task", task, "--repo", repo)
	if code == 0 || !strings.Contains(stderr, "opted out") {
		t.Errorf("write: code %d, stderr %s", code, stderr)
	}
	_, stderr, code = runMain(t, "explore", "--task", task, "--dir", repo)
	if code == 0 || !strings.Contains(stderr, "opted out") {
		t.Errorf("explore: code %d, stderr %s", code, stderr)
	}
	entries, err := os.ReadDir(filepath.Join(state, "baton", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("runs created despite the opt-out: %v", entries)
	}
}

func TestWorkersListVersion(t *testing.T) {
	setup(t)
	stdout, _, code := runMain(t, "workers")
	if code != 0 || !strings.Contains(stdout, "mistral") || !strings.Contains(stdout, "vibe") || !strings.Contains(stdout, "cheap") {
		t.Errorf("workers: code %d\n%s", code, stdout)
	}
	stdout, _, code = runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, "no runs") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	stdout, _, code = runMain(t, "--version")
	if code != 0 || !strings.Contains(stdout, "baton "+version.Version) {
		t.Errorf("version: code %d\n%s", code, stdout)
	}
	// usage errors exit 2
	_, _, code = runMain(t, "explore")
	if code != 2 {
		t.Errorf("explore without --task: code %d", code)
	}
	_, _, code = runMain(t, "nope")
	if code != 2 {
		t.Errorf("unknown command: code %d", code)
	}
}

// TestWorkersShowsArgs is milestone 4a: baton workers shows the worker's extra args.
func TestWorkersShowsArgs(t *testing.T) {
	setupWorker(t, "mistral", "vibe", 2, []string{"-p", "local"})
	stdout, _, code := runMain(t, "workers")
	if code != 0 || !strings.Contains(stdout, "-p local") {
		t.Errorf("workers: code %d\n%s", code, stdout)
	}
}

// TestNoHomeDirIsAnError is robustness C1 item 6: with HOME unset and no XDG dir set,
// Main reports the config/state dir error instead of falling back to a relative path,
// which would write baton's state into the current directory.
func TestNoHomeDirIsAnError(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	// run from a temp dir so a relative fallback would write there, not into the repo
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(oldWd) })
	_, stderr, code := runMain(t, "list")
	if code != 1 || !strings.Contains(stderr, "no config directory") {
		t.Errorf("list with no HOME: code %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(".local"); !os.IsNotExist(err) {
		t.Errorf("state written to a relative path: %v", err)
	}
	if _, err := os.Stat(".config"); !os.IsNotExist(err) {
		t.Errorf("config written to a relative path: %v", err)
	}
}

func TestShowAndListAfterRun(t *testing.T) {
	state := setup(t)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	if _, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir); code != 0 {
		t.Fatalf("explore: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	stdout, _, code := runMain(t, "show", id)
	if code != 0 || !strings.Contains(stdout, `"status": "done"`) || !strings.Contains(stdout, "--- mistral's report ---") {
		t.Errorf("show: code %d\n%s", code, stdout)
	}
	stdout, _, code = runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, id) || !strings.Contains(stdout, "explore") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	// show with the id after the flags still parses
	stdout, _, code = runMain(t, "show", id)
	if code != 0 {
		t.Errorf("show again: code %d", code)
	}
	_ = stdout
}

// TestShowRejectsTraversalIDs is robustness C2 item 2 at the command level: `baton
// show ../x` and friends cannot read a result.json outside the runs directory, here
// with one planted exactly where the traversal would read it.
func TestShowRejectsTraversalIDs(t *testing.T) {
	state := setup(t)
	// <state>/baton/x/result.json is what "../x" resolves to from the runs directory
	outside := filepath.Join(state, "baton", "x")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(outside, "result.json"), `{"id": "x", "mode": "explore", "status": "done"}`)
	for _, args := range [][]string{{"show", "../x"}, {"diff", "../x"}, {"show", "a/b"}, {"clean", ".."}} {
		_, stderr, code := runMain(t, args...)
		if code == 0 || !strings.Contains(stderr, "no run") {
			t.Errorf("%v: code %d, stderr %q", args, code, stderr)
		}
	}
}

// TestExploreIDLeadingDash is robustness C2 item 3 at the command level: --id=-foo is
// refused instead of creating a run no command could address.
func TestExploreIDLeadingDash(t *testing.T) {
	state := setup(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	_, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--id=-foo")
	if code == 0 || !strings.Contains(stderr, "--id") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
	entries, err := os.ReadDir(filepath.Join(state, "baton", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("a run was created despite the refused id: %v", entries)
	}
}

func TestTimeLimitEnforced(t *testing.T) {
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	shrinkGrace := func(t *testing.T) {
		t.Helper()
		old := timeLimitGrace
		timeLimitGrace = 300 * time.Millisecond
		t.Cleanup(func() { timeLimitGrace = old })
	}

	t.Run("no status line", func(t *testing.T) {
		state := setup(t)
		shrinkGrace(t)
		t.Setenv("BATON_FAKE_SLEEP", "30")
		start := time.Now()
		stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--time-limit", "1")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if elapsed := time.Since(start); elapsed > 20*time.Second {
			t.Errorf("took %v; baton should kill the worker at the time limit, not wait out the sleep", elapsed)
		}
		if !strings.Contains(stdout, `"status": "timed out"`) {
			t.Errorf("stdout:\n%s", stdout)
		}
		if res := loadResult(t, state, runID(t, state)); res["status"] != "timed out" {
			t.Errorf("result: %v", res)
		}
	})

	t.Run("status line kept", func(t *testing.T) {
		state := setup(t)
		shrinkGrace(t)
		// the worker prints its report and STATUS line, then sleeps past the limit
		t.Setenv("BATON_FAKE_SLEEP_AFTER", "30")
		stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--time-limit", "1")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, `"status": "done, hit the time limit"`) {
			t.Errorf("stdout:\n%s", stdout)
		}
		// the record writes the new form: the status and the limit as separate fields
		if res := loadResult(t, state, runID(t, state)); res["status"] != "done" || res["limit"] != "time" {
			t.Errorf("result: %v", res)
		}
	})
}

// TestFailedThenTimedOutKeepsError is robustness C2 item 4: a worker that failed (its
// stderr tail is the outcome's error) and then hung past baton's deadline reads
// "timed out", but the record keeps the failure text — today the error was dropped
// because the status was no longer "failed".
func TestFailedThenTimedOutKeepsError(t *testing.T) {
	state := setup(t)
	old := timeLimitGrace
	timeLimitGrace = 300 * time.Millisecond
	t.Cleanup(func() { timeLimitGrace = old })
	// the worker prints its report and the failure lines, then hangs; baton kills it
	// at the time limit + grace
	t.Setenv("BATON_FAKE_EXIT", "1")
	t.Setenv("BATON_FAKE_STATUS", "none")
	t.Setenv("BATON_FAKE_SLEEP_AFTER", "30")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--time-limit", "1")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"status": "timed out"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	res := loadResult(t, state, runID(t, state))
	if res["status"] != "timed out" {
		t.Errorf("status: %v", res["status"])
	}
	errStr, _ := res["error"].(string)
	if !strings.Contains(errStr, "fake error line") {
		t.Errorf("the failure text was dropped: %v", res)
	}
}

// TestDiffCleanedOrGoneWorktree is robustness C2 item 5 at the command level: `baton
// diff` of a cleaned run says the run was cleaned, and of a run whose worktree was
// deleted by hand says the worktree is gone — not that its .git was changed.
func TestDiffCleanedOrGoneWorktree(t *testing.T) {
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")

	t.Run("cleaned run", func(t *testing.T) {
		state := setup(t)
		repo := newRepo(t)
		if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
			t.Fatalf("write: code %d, stderr %s", code, stderr)
		}
		id := runID(t, state)
		if _, stderr, code := runMain(t, "clean", id); code != 0 {
			t.Fatalf("clean: code %d, stderr %s", code, stderr)
		}
		_, stderr, code := runMain(t, "diff", id)
		if code == 0 || !strings.Contains(stderr, "was cleaned") {
			t.Errorf("diff of a cleaned run: code %d, stderr %q", code, stderr)
		}
	})

	t.Run("worktree deleted by hand", func(t *testing.T) {
		state := setup(t)
		repo := newRepo(t)
		if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
			t.Fatalf("write: code %d, stderr %s", code, stderr)
		}
		id := runID(t, state)
		if err := os.RemoveAll(filepath.Join(state, "baton", "worktrees", id)); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runMain(t, "diff", id)
		if code == 0 || !strings.Contains(stderr, "the worktree is gone (cleaned or deleted)") {
			t.Errorf("diff of a deleted worktree: code %d, stderr %q", code, stderr)
		}
		if strings.Contains(stderr, ".git was changed") {
			t.Errorf("a missing worktree reported as tampering: %q", stderr)
		}
	})
}

// TestIgnoredBudgetFlagsAreSaid is robustness C2 item 6: when the user passes a budget
// flag the worker's CLI ignores, one line on stderr says so; flags the CLI honours and
// defaults that were not passed print nothing.
func TestIgnoredBudgetFlagsAreSaid(t *testing.T) {
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	explore := func(t *testing.T, extra ...string) (stdout, stderr string, code int) {
		t.Helper()
		args := append([]string{"explore", "--task", task, "--dir", t.TempDir()}, extra...)
		return runMain(t, args...)
	}

	t.Run("codex ignores both", func(t *testing.T) {
		setupCLI(t, "coder", "codex")
		_, stderr, code := explore(t, "--max-turns", "5")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if !strings.Contains(stderr, "baton: coder (codex) has no turn limit; only --time-limit applies") {
			t.Errorf("stderr lacks the turn-limit note:\n%s", stderr)
		}
		if strings.Contains(stderr, "token limit") {
			t.Errorf("stderr mentions a token limit not passed:\n%s", stderr)
		}
		_, stderr, code = explore(t, "--max-tokens", "1000")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if !strings.Contains(stderr, "baton: coder (codex) has no token limit; only --time-limit applies") {
			t.Errorf("stderr lacks the token-limit note:\n%s", stderr)
		}
		// no budget flags passed: nothing printed
		_, stderr, code = explore(t)
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if strings.Contains(stderr, "has no ") {
			t.Errorf("stderr notes a limit although no budget flag was passed:\n%s", stderr)
		}
	})

	t.Run("vibe honours both", func(t *testing.T) {
		setupCLI(t, "mistral", "vibe")
		_, stderr, code := explore(t, "--max-turns", "5", "--max-tokens", "1000")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if strings.Contains(stderr, "has no ") {
			t.Errorf("stderr notes an ignored limit for vibe:\n%s", stderr)
		}
	})

	t.Run("claude honours turns only", func(t *testing.T) {
		setupCLI(t, "claude", "claude")
		_, stderr, code := explore(t, "--max-turns", "5")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if strings.Contains(stderr, "has no ") {
			t.Errorf("stderr notes the honoured turn limit:\n%s", stderr)
		}
		_, stderr, code = explore(t, "--max-tokens", "1000")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if !strings.Contains(stderr, "baton: claude (claude) has no token limit; only --time-limit applies") {
			t.Errorf("stderr lacks the token-limit note:\n%s", stderr)
		}
	})
}

// TestVibeLimitEndToEnd is robustness C2 item 7 end to end: vibe exits 3 for any of its
// limits, and the export's outcome says which one — the record, the printed result,
// list and show all say which limit was hit.
func TestVibeLimitEndToEnd(t *testing.T) {
	state := setup(t)
	t.Setenv("BATON_FAKE_OUTCOME", "token_limit")
	t.Setenv("BATON_FAKE_EXIT", "3")
	t.Setenv("BATON_FAKE_STATUS", "STATUS: partial")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"status": "partial, hit the token limit"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["status"] != "partial" || res["limit"] != "tokens" {
		t.Errorf("result: %v", res)
	}
	stdout, _, code = runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, "partial, hit the token limit") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	stdout, _, code = runMain(t, "show", id)
	if code != 0 || !strings.Contains(stdout, `"status": "partial, hit the token limit"`) {
		t.Errorf("show: code %d\n%s", code, stdout)
	}
}

// TestLiveRunReadsAsRunning is robustness C2 item 8: a record with no status yet — the
// initial record saved at claim time, while the run is still going — reads as running
// in list and show, not as "?" or a "no report yet" error.
func TestLiveRunReadsAsRunning(t *testing.T) {
	setup(t)
	// the initial record of a run still going: claimed and saved, no status yet
	id := "1220-120000-live"
	if _, err := run.ClaimID(id, "task"); err != nil {
		t.Fatal(err)
	}
	if err := run.Save(&run.Record{ID: id, Mode: types.ModeExplore, Worker: "mistral", Dir: t.TempDir(), Created: now()}); err != nil {
		t.Fatal(err)
	}
	stdout, _, code := runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, "running") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	stdout, _, code = runMain(t, "show", id)
	if code != 0 {
		t.Errorf("show of a live run: code %d\n%s", code, stdout)
	}
	if !strings.Contains(stdout, `"status": "running"`) {
		t.Errorf("show:\n%s", stdout)
	}
	if !strings.Contains(stdout, "still running") {
		t.Errorf("show lacks the still-running note:\n%s", stdout)
	}
}

func TestTransientRetry(t *testing.T) {
	state := setup(t)
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	// the first attempt fails with the keyring timeout, the retry succeeds
	t.Setenv("BATON_FAKE_TRANSIENT", "1")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"status": "done"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["status"] != "done" || res["rounds"] != float64(1) {
		t.Errorf("result: %v", res)
	}
	// two attempts happened, the second in the fresh export-1-retry dir
	if data, err := os.ReadFile(filepath.Join(logDir, "calls.log")); err != nil || strings.Count(string(data), "\n") != 2 {
		t.Errorf("calls: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "runs", id, "export-1-retry", "export.json")); err != nil {
		t.Errorf("retry export: %v", err)
	}
	// the retry is the same round, not a new one
	if _, err := os.Stat(filepath.Join(state, "baton", "runs", id, "prompt-2.md")); !os.IsNotExist(err) {
		t.Errorf("the retry created a round 2 prompt")
	}
}

// TestCleanReportsFailure is fix 5: a worktree that cannot be removed (here: locked)
// makes clean fail and leaves the record uncleaned, so the failure is visible.
func TestCleanReportsFailure(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	wt := filepath.Join(state, "baton", "worktrees", id)
	gitCmd(t, repo, "worktree", "lock", wt)
	_, stderr, code := runMain(t, "clean", id)
	if code == 0 || !strings.Contains(stderr, "could not remove the worktree") {
		t.Errorf("clean of a locked worktree: code %d, stderr %s", code, stderr)
	}
	if res := loadResult(t, state, id); res["cleaned"] != nil {
		t.Errorf("cleaned set despite the failure: %v", res)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("worktree gone despite the error: %v", err)
	}
	gitCmd(t, repo, "worktree", "unlock", wt)
	if _, stderr, code := runMain(t, "clean", id); code != 0 {
		t.Fatalf("clean after unlock: code %d, stderr %s", code, stderr)
	}
	if res := loadResult(t, state, id); res["cleaned"] != "worktree and branch" {
		t.Errorf("cleaned: %v", res)
	}
}

// TestApplyReportsCleanupFailure is fix 5's apply half: the diff is already applied when
// the cleanup fails, so apply says so and leaves the record applied but not cleaned.
func TestApplyReportsCleanupFailure(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	wt := filepath.Join(state, "baton", "worktrees", id)
	gitCmd(t, repo, "worktree", "lock", wt)
	_, stderr, code := runMain(t, "apply", id)
	if code == 0 || !strings.Contains(stderr, "cleanup failed") || !strings.Contains(stderr, "stays applied") {
		t.Errorf("apply with a locked worktree: code %d, stderr %s", code, stderr)
	}
	// the diff is applied all the same
	if data, _ := os.ReadFile(filepath.Join(repo, "fake-work.txt")); string(data) != "written by the fake worker\n" {
		t.Errorf("repo fake-work.txt: %q", data)
	}
	res := loadResult(t, state, id)
	if res["applied"] == nil || res["cleaned"] != nil {
		t.Errorf("result: %v", res)
	}
	gitCmd(t, repo, "worktree", "unlock", wt)
	if _, stderr, code := runMain(t, "clean", id); code != 0 {
		t.Fatalf("clean after unlock: code %d, stderr %s", code, stderr)
	}
}

// TestReportKeptPerRound is robustness B item 2: every round's report is kept as
// report-<round>.md, round 1 included; report.md stays the latest.
func TestReportKeptPerRound(t *testing.T) {
	state := setup(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	if _, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir()); code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	d := filepath.Join(state, "baton", "runs", id)
	latest, err := os.ReadFile(filepath.Join(d, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	round1, err := os.ReadFile(filepath.Join(d, "report-1.md"))
	if err != nil {
		t.Fatalf("report-1.md: %v", err)
	}
	if string(round1) != string(latest) {
		t.Errorf("report-1.md differs from report.md:\n%s\n---\n%s", round1, latest)
	}
}

// TestAttemptStderrLogsKept is robustness B item 3: every attempt keeps its own stderr
// log, named like its stdout log — stderr-1.log and stderr-1-retry.log — and the
// adapter parses the attempt's own log (the retry still sees the first attempt's
// keyring error as transient, from stderr-1.log).
func TestAttemptStderrLogsKept(t *testing.T) {
	state := setup(t)
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })
	// the first attempt fails with the keyring timeout, the retry succeeds
	t.Setenv("BATON_FAKE_TRANSIENT", "1")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	if _, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir()); code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	d := filepath.Join(state, "baton", "runs", id)
	first, err := os.ReadFile(filepath.Join(d, "stderr-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "keyring") {
		t.Errorf("stderr-1.log lacks the first attempt's keyring error:\n%s", first)
	}
	if _, err := os.Stat(filepath.Join(d, "stderr-1-retry.log")); err != nil {
		t.Errorf("stderr-1-retry.log: %v", err)
	}
}

// TestContinueAppendsAfterFinish is robustness B item 4: the follow-up joins task.md
// only after finishWrite succeeded. A finish that fails (here: the review inside it)
// leaves no follow-up behind, and a retry appends it exactly once.
func TestContinueAppendsAfterFinish(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	taskPath := filepath.Join(state, "baton", "runs", id, "task.md")
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests for the corner case.\n")
	// a round that fails before it is committed leaves task.md alone
	working := sandboxCommand
	breakSandbox(t)
	if _, _, code := runMain(t, "write", "--continue", id, "--task", more); code == 0 {
		t.Fatal("expected the broken round to fail")
	}
	if taskMD := readText(t, taskPath); strings.Contains(taskMD, "Follow-up") {
		t.Errorf("a failed round left the follow-up in task.md:\n%s", taskMD)
	}
	// a committed round with --review: the follow-up is in task.md exactly once, and the
	// reviewer was given it (the review run's task is the author's task.md at review time)
	sandboxCommand = working
	if _, stderr, code := runMain(t, "write", "--continue", id, "--task", more, "--review"); code != 0 {
		t.Fatalf("continue --review: code %d, stderr %s", code, stderr)
	}
	if n := strings.Count(readText(t, taskPath), "Follow-up (round"); n != 1 {
		t.Errorf("task.md has %d follow-ups, want 1", n)
	}
	var reviewTask string
	for _, r := range run.List() {
		if r.Of == id {
			reviewTask = readText(t, filepath.Join(state, "baton", "runs", r.ID, "task.md"))
		}
	}
	if !strings.Contains(reviewTask, "corner case") {
		t.Errorf("the review was not given the follow-up:\n%s", reviewTask)
	}
}

// breakSandbox replaces the sandbox command with one that fails, as a sandbox setup
// error would; runWorker then returns an error before the worker ever runs.
func breakSandbox(t *testing.T) {
	t.Helper()
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		return nil, nil, nil, errors.New("sandbox unavailable")
	}
	t.Cleanup(func() { sandboxCommand = old })
}

// TestFailedRunLeavesRecord is robustness B item 5: when runWorker returns an error,
// the run's record is saved with status failed and the error set, for explore, write
// and review alike, so list shows what happened.
func TestFailedRunLeavesRecord(t *testing.T) {
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")

	t.Run("explore", func(t *testing.T) {
		state := setup(t)
		breakSandbox(t)
		if _, _, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir()); code == 0 {
			t.Fatal("expected the explore to fail")
		}
		id := runID(t, state)
		res := loadResult(t, state, id)
		errStr, _ := res["error"].(string)
		if res["status"] != "failed" || !strings.Contains(errStr, "sandbox unavailable") {
			t.Errorf("result: %v", res)
		}
		stdout, _, code := runMain(t, "list")
		if code != 0 || !strings.Contains(stdout, id) || !strings.Contains(stdout, "failed") {
			t.Errorf("list: code %d\n%s", code, stdout)
		}
	})

	t.Run("write", func(t *testing.T) {
		state := setup(t)
		repo := newRepo(t)
		breakSandbox(t)
		if _, _, code := runMain(t, "write", "--task", task, "--repo", repo); code == 0 {
			t.Fatal("expected the write to fail")
		}
		id := runID(t, state)
		res := loadResult(t, state, id)
		errStr, _ := res["error"].(string)
		if res["status"] != "failed" || !strings.Contains(errStr, "sandbox unavailable") {
			t.Errorf("result: %v", res)
		}
		// the worktree was created before the run failed, and the record says so
		if res["worktree"] == nil {
			t.Errorf("result lacks the worktree: %v", res)
		}
	})

	t.Run("review", func(t *testing.T) {
		state, repo := setupReview(t)
		if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
			t.Fatalf("write: code %d, stderr %s", code, stderr)
		}
		authorID := runID(t, state)
		breakSandbox(t)
		if _, _, code := runMain(t, "review", authorID); code == 0 {
			t.Fatal("expected the review to fail")
		}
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
		errStr, _ := res["error"].(string)
		if res["status"] != "failed" || !strings.Contains(errStr, "sandbox unavailable") {
			t.Errorf("result: %v", res)
		}
	})
}

// TestLiveRunHasRecord is robustness B item 6: explore saves an initial result.json
// (no status yet) right after claiming the id, so a run that is still going has a
// record — and Prune's "no result.json after a day" rule cannot delete it.
func TestLiveRunHasRecord(t *testing.T) {
	state := setup(t)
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
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	done := make(chan int, 1)
	go func() {
		_, _, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
		done <- code
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the run never reached the sandbox")
	}
	// the run is claimed and under way: its record exists, with no status yet
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["mode"] != "explore" {
		t.Errorf("result: %v", res)
	}
	if _, ok := res["status"]; ok {
		t.Errorf("the live run's record already has a status: %v", res)
	}
	// Prune's "no result.json after a day" rule cannot delete a run that is still going
	dir := filepath.Join(state, "baton", "runs", id)
	twoDaysAgo := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(dir, twoDaysAgo, twoDaysAgo); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runMain(t, "list"); code != 0 {
		t.Errorf("list: code %d", code)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Prune deleted the live run: %v", err)
	}
	releaseFn()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("explore: code %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the run never finished")
	}
}

// TestContinueAfterFailedRound is robustness B item 7: a round that failed inside the
// attempt, after creating its export dir, must not block the next attempt at the same
// round — today that fails every later write --continue with "file exists".
func TestContinueAfterFailedRound(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	// round 2 fails inside the attempt, after the export dir was created
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		return nil, nil, nil, errors.New("sandbox unavailable")
	}
	t.Cleanup(func() { sandboxCommand = old })
	if _, _, code := runMain(t, "write", "--continue", id, "--task", more); code == 0 {
		t.Fatal("expected the round to fail")
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "runs", id, "export-2")); err != nil {
		t.Fatalf("the failed round left no export-2 dir: %v", err)
	}
	// the retry runs the same round again and succeeds
	sandboxCommand = old
	if _, stderr, code := runMain(t, "write", "--continue", id, "--task", more); code != 0 {
		t.Fatalf("retry: code %d, stderr %s", code, stderr)
	}
	if res := loadResult(t, state, id); res["rounds"] != float64(2) {
		t.Errorf("rounds: %v", res["rounds"])
	}
}

// TestWriteContinueRechecksOptOut is fix 9's first half: the repo may have refused the
// worker since the first round, and a refused round leaves no follow-up in task.md.
func TestWriteContinueRechecksOptOut(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	gitCmd(t, repo, "config", "baton.mistral", "false")
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	_, stderr, code := runMain(t, "write", "--continue", id, "--task", more)
	if code == 0 || !strings.Contains(stderr, "opted out") {
		t.Errorf("continue after the opt-out: code %d, stderr %s", code, stderr)
	}
	taskMD, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(taskMD), "Follow-up") {
		t.Errorf("task.md gained the follow-up despite the refused round:\n%s", taskMD)
	}
}

// TestWriteContinueFailedRoundKeepsTaskMD is fix 9's second half: the follow-up joins
// task.md only after the round ran, so a round that never ran leaves no duplicate behind.
func TestWriteContinueFailedRoundKeepsTaskMD(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	// the round never runs: the sandbox command itself fails
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		return nil, nil, nil, errors.New("sandbox unavailable")
	}
	t.Cleanup(func() { sandboxCommand = old })
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	if _, stderr, code := runMain(t, "write", "--continue", id, "--task", more); code == 0 {
		t.Errorf("continue with a broken sandbox: code 0, stderr %s", stderr)
	}
	taskMD, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(taskMD), "Follow-up") {
		t.Errorf("a round that never ran left the follow-up in task.md:\n%s", taskMD)
	}
	if res := loadResult(t, state, id); res["rounds"] != float64(1) {
		t.Errorf("rounds: %v", res["rounds"])
	}
}

// TestWriteContinueNoFinishedRound is robustness C1 item 8: write --continue on a run
// whose first round never finished (no report.md) says so, instead of surfacing a raw
// open error.
func TestWriteContinueNoFinishedRound(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	// the first round never finishes: the sandbox command fails before the worker runs,
	// so the run has a record but no report.md
	breakSandbox(t)
	if _, _, code := runMain(t, "write", "--task", task, "--repo", repo); code == 0 {
		t.Fatal("expected the write to fail")
	}
	id := runID(t, state)
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	_, stderr, code := runMain(t, "write", "--continue", id, "--task", more)
	if code == 0 || !strings.Contains(stderr, "run "+id+" has no report yet: its first round never finished") {
		t.Errorf("continue with no finished round: code %d, stderr %s", code, stderr)
	}
}

// TestWriteRecordFromClaim is robustness C1 item 9: cmdWrite saves its record right
// after ClaimID, before the worktree exists, so a write that fails at worktree creation
// still leaves a record — status failed with the error — that list shows and clean can
// remove.
func TestWriteRecordFromClaim(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	// worktree creation fails after the claim: the base ref does not exist
	if _, _, code := runMain(t, "write", "--task", task, "--repo", repo, "--base", "no-such-ref"); code == 0 {
		t.Fatal("expected the write to fail")
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	errStr, _ := res["error"].(string)
	if res["mode"] != "write" || res["status"] != "failed" || errStr == "" {
		t.Errorf("result: %v", res)
	}
	// list shows the run
	stdout, _, code := runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, id) || !strings.Contains(stdout, "failed") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	// clean can remove it
	if _, stderr, code := runMain(t, "clean", id); code != 0 {
		t.Errorf("clean: code %d, stderr %s", code, stderr)
	}
}

// TestRunLockBusy is robustness C1 item 1: while another baton command holds a run's
// lock, write --continue, review, apply and clean fail at once with the busy message
// instead of touching the run; once the lock is free they work again.
func TestRunLockBusy(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	held, err := run.LockRun(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Release() })
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	for _, args := range [][]string{
		{"write", "--continue", id, "--task", more},
		{"review", id},
		{"apply", id},
		{"clean", id},
	} {
		_, stderr, code := runMain(t, args...)
		if code == 0 || !strings.Contains(stderr, "run "+id+" is busy (another baton command is using it)") {
			t.Errorf("%v: code %d, stderr %q", args, code, stderr)
		}
	}
	// nothing was touched: no review run was created, the run is still open
	if ids := runIDs(t, state); len(ids) != 1 {
		t.Errorf("runs created despite the busy lock: %v", ids)
	}
	if res := loadResult(t, state, id); res["applied"] != nil || res["cleaned"] != nil {
		t.Errorf("run changed despite the busy lock: %v", res)
	}
	held.Release()
	if _, stderr, code := runMain(t, "clean", id); code != 0 {
		t.Errorf("clean after release: code %d, stderr %s", code, stderr)
	}
}

// blockSandbox replaces the sandbox command with one that blocks until released, like
// TestLiveRunHasRecord's; it returns a function that releases the block.
func blockSandbox(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	enterCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		enterOnce.Do(func() { close(enterCh) })
		<-releaseCh
		return argv, os.Environ(), func() {}, nil
	}
	t.Cleanup(func() {
		sandboxCommand = old
		releaseOnce.Do(func() { close(releaseCh) })
	})
	return enterCh, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

// TestApplyDuringContinue is robustness C1 item 1's motivating scenario: an apply during
// a running write --continue fails at once with the busy message instead of applying
// half-finished edits and removing the worktree under the worker.
func TestApplyDuringContinue(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Also add tests.\n")
	entered, release := blockSandbox(t)
	done := make(chan int, 1)
	go func() {
		_, _, code := runMain(t, "write", "--continue", id, "--task", more)
		done <- code
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the continue never reached the sandbox")
	}
	// apply during the running continue fails at once and touches nothing
	start := time.Now()
	_, stderr, code := runMain(t, "apply", id)
	if code == 0 || !strings.Contains(stderr, "run "+id+" is busy (another baton command is using it)") {
		t.Errorf("apply during continue: code %d, stderr %s", code, stderr)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("apply took %v; it should fail at once, not wait for the lock", elapsed)
	}
	if res := loadResult(t, state, id); res["applied"] != nil {
		t.Errorf("applied despite the busy lock: %v", res)
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "worktrees", id)); err != nil {
		t.Errorf("worktree removed under the worker: %v", err)
	}
	release()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("continue: code %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the continue never finished")
	}
	// after the continue finished, apply works
	if _, stderr, code := runMain(t, "apply", id); code != 0 {
		t.Errorf("apply after continue: code %d, stderr %s", code, stderr)
	}
}

// TestWriteHoldsItsLock is robustness C1 item 1 for a new write: while the write runs it
// holds its run's lock, so clean fails at once with the busy message instead of removing
// the worktree under the worker; after the write finishes, clean works.
func TestWriteHoldsItsLock(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	entered, release := blockSandbox(t)
	done := make(chan int, 1)
	go func() {
		_, _, code := runMain(t, "write", "--task", task, "--repo", repo)
		done <- code
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the write never reached the sandbox")
	}
	id := runID(t, state)
	_, stderr, code := runMain(t, "clean", id)
	if code == 0 || !strings.Contains(stderr, "run "+id+" is busy (another baton command is using it)") {
		t.Errorf("clean during write: code %d, stderr %s", code, stderr)
	}
	release()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("write: code %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the write never finished")
	}
	if _, stderr, code := runMain(t, "clean", id); code != 0 {
		t.Errorf("clean after write: code %d, stderr %s", code, stderr)
	}
}

// readText reads a file the test expects to exist.
func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestNoRetryAfterDeadline: a worker that baton killed at its time limit is not retried,
// even when its stderr reads as a transient failure: a retry would get a whole new time
// limit.
func TestNoRetryAfterDeadline(t *testing.T) {
	state := setup(t)
	old, oldWait := timeLimitGrace, retryWait
	timeLimitGrace, retryWait = 300*time.Millisecond, time.Millisecond
	t.Cleanup(func() { timeLimitGrace, retryWait = old, oldWait })
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	t.Setenv("BATON_FAKE_TRANSIENT_HANG", "1")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	if _, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--time-limit", "1"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if calls, _ := os.ReadFile(filepath.Join(logDir, "calls.log")); strings.Count(string(calls), "call") != 1 {
		t.Errorf("the worker ran %d times, want once", strings.Count(string(calls), "call"))
	}
	if res := loadResult(t, state, runID(t, state)); res["status"] != "timed out" {
		t.Errorf("status: %v", res["status"])
	}
}

// TestNoRetryAfterCLILimit: a run the CLI itself stopped at one of its limits (vibe exit
// 3) is not retried even when its stderr reads as a transient failure.
func TestNoRetryAfterCLILimit(t *testing.T) {
	state := setup(t)
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	t.Setenv("BATON_FAKE_EXIT", "3")
	t.Setenv("BATON_FAKE_STATUS", "none")
	t.Setenv("BATON_FAKE_OUTCOME", "time_limit")
	t.Setenv("BATON_FAKE_KEYRING", "1")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	if _, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir()); code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if calls, _ := os.ReadFile(filepath.Join(logDir, "calls.log")); strings.Count(string(calls), "call") != 1 {
		t.Errorf("the worker ran %d times, want once", strings.Count(string(calls), "call"))
	}
	if res := loadResult(t, state, runID(t, state)); res["status"] != "timed out" {
		t.Errorf("status: %v", res["status"])
	}
}

// TestDeadRunShowsInterrupted: a record with no status whose baton is gone (no process
// holds its lock) reads as interrupted in list and show, not as running forever.
func TestDeadRunShowsInterrupted(t *testing.T) {
	state := setup(t)
	dir := filepath.Join(state, "baton", "runs", "0101-000000-dead")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "result.json"), fmt.Sprintf(`{"id": "0101-000000-dead", "mode": "explore", "worker": "mistral", "created": %d}`, time.Now().Unix()))
	stdout, stderr, code := runMain(t, "list")
	if code != 0 || !strings.Contains(stdout, "interrupted") || strings.Contains(stdout, "running") {
		t.Errorf("list: code %d, stderr %s, stdout:\n%s", code, stderr, stdout)
	}
	stdout, _, _ = runMain(t, "show", "0101-000000-dead")
	if !strings.Contains(stdout, "was interrupted") {
		t.Errorf("show:\n%s", stdout)
	}
	if frame := watchFrame(time.Now()); !strings.Contains(frame, "0 running") || !strings.Contains(frame, "interrupted") {
		t.Errorf("watch:\n%s", frame)
	}
}

// TestNoWorktreeRunApplyDiff: a write run that failed before its worktree existed (a bad
// --base) says so on apply and diff, and clean has nothing to remove.
func TestNoWorktreeRunApplyDiff(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Task\nDo it.\n")
	if _, _, code := runMain(t, "write", "--task", task, "--repo", repo, "--base", "no-such-ref"); code == 0 {
		t.Fatal("write with a bad --base succeeded")
	}
	id := runID(t, state)
	for _, cmd := range []string{"apply", "diff"} {
		if _, stderr, code := runMain(t, cmd, id); code == 0 || !strings.Contains(stderr, "never got a worktree") {
			t.Errorf("%s: code %d, stderr %s", cmd, code, stderr)
		}
	}
	if stdout, stderr, code := runMain(t, "clean", id); code != 0 || !strings.Contains(stdout, "Nothing to remove") {
		t.Errorf("clean: code %d, stdout %s, stderr %s", code, stdout, stderr)
	}
}
