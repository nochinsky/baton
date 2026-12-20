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
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/version"
)

// The test binary doubles as a fake worker CLI: with BATON_FAKE_VIBE or BATON_FAKE_CLAUDE
// set it acts as that worker instead of running tests (the pattern hold's sandbox_test.go
// uses); with BATON_FAKE_CLI set it plays any CLI for doctor; with BATON_FAKE_BY_ARGV set
// it plays either worker CLI, told apart by the adapter's argv, so one test can host a
// vibe and a claude worker.
func TestMain(m *testing.M) {
	switch {
	case os.Getenv("BATON_FAKE_BY_ARGV") != "":
		// the claude adapter's argv has -p, vibe's has --prompt-file
		if slices.Contains(os.Args[1:], "-p") {
			os.Exit(fakeClaude(os.Args[1:]))
		}
		os.Exit(fakeVibe(os.Args[1:]))
	case os.Getenv("BATON_FAKE_VIBE") != "":
		os.Exit(fakeVibe(os.Args[1:]))
	case os.Getenv("BATON_FAKE_CLAUDE") != "":
		os.Exit(fakeClaude(os.Args[1:]))
	case os.Getenv("BATON_FAKE_CLI") != "":
		os.Exit(fakeCLI(os.Args[1:]))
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

// fakeClaude plays the claude CLI: it reads the prompt from stdin, prints the
// --output-format json result object and exits 0. BATON_FAKE_LOG logs the argv and the
// prompt; BATON_FAKE_CLAUDE_API_ERROR makes the result an is_error one with that
// api_error_status; BATON_FAKE_CLAUDE_EXIT sets the exit code (with stderr lines);
// BATON_FAKE_VERDICT makes the report a review report ending in a VERDICT line (and no
// STATUS line).
func fakeClaude(args []string) int {
	prompt, _ := io.ReadAll(os.Stdin)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
	}
	result := map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "api_error_status": nil,
		"num_turns":   4,
		"result":      "fake claude report: investigated the code\nSTATUS: done",
		"stop_reason": "end_turn", "terminal_reason": "completed",
		"total_cost_usd": 0.00069,
		"usage": map[string]any{
			"input_tokens": 2, "cache_creation_input_tokens": 0,
			"cache_read_input_tokens": 11787, "output_tokens": 10,
		},
	}
	if s := os.Getenv("BATON_FAKE_CLAUDE_API_ERROR"); s != "" {
		n, _ := strconv.Atoi(s)
		result["is_error"] = true
		result["subtype"] = "error_api"
		result["api_error_status"] = n
		result["result"] = ""
	}
	if v := os.Getenv("BATON_FAKE_VERDICT"); v != "" {
		result["result"] = "fake claude review: read the diff and the code around it\nVERDICT: " + v
	}
	data, _ := json.Marshal(result)
	fmt.Println(string(data))
	code := 0
	if s := os.Getenv("BATON_FAKE_CLAUDE_EXIT"); s != "" {
		code, _ = strconv.Atoi(s)
	}
	if code != 0 {
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(os.Stderr, "fake claude error line %d\n", i)
		}
	}
	return code
}

// fakeVibe plays the vibe CLI: it reads --prompt-file, --workdir and --output-dir, writes
// an export.json into the output dir, prints a report ending in a STATUS line, and in
// write mode (the prompt says "You are a worker agent") appends a line to fake-work.txt
// in the workdir. BATON_FAKE_SLEEP sleeps before printing, BATON_FAKE_SLEEP_AFTER after;
// BATON_FAKE_TRANSIENT fails the attempt whose output dir is not the "-retry" one with
// the OS keyring timeout on stderr.
func fakeVibe(args []string) int {
	var promptFile, workdir, outputDir string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--prompt-file":
			if i+1 < len(args) {
				i++
				promptFile = args[i]
			}
		case "--workdir":
			if i+1 < len(args) {
				i++
				workdir = args[i]
			}
		case "--output-dir":
			if i+1 < len(args) {
				i++
				outputDir = args[i]
			}
		}
	}
	prompt, _ := os.ReadFile(promptFile)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
		if f, err := os.OpenFile(filepath.Join(log, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString("call\n")
			f.Close()
		}
	}
	if s := os.Getenv("BATON_FAKE_SLEEP"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			time.Sleep(time.Duration(n) * time.Second)
		}
	}
	if os.Getenv("BATON_FAKE_TRANSIENT") != "" && !strings.HasSuffix(outputDir, "-retry") {
		fmt.Fprintln(os.Stderr, "Can't read your Mistral sign-in from the credential store (The OS keyring has not answered for OIDC credentials)")
		return 1
	}
	if outputDir != "" {
		os.MkdirAll(outputDir, 0o755)
		export := map[string]any{
			"usage":       map[string]any{"input_tokens": 10, "cached_input_tokens": 2, "output_tokens": 5},
			"stop_reason": "end_turn",
		}
		if os.Getenv("BATON_FAKE_USAGE_NULL") != "" {
			export["usage"] = nil
		}
		data, _ := json.Marshal(export)
		os.WriteFile(filepath.Join(outputDir, "export.json"), data, 0o644)
	}
	if strings.Contains(string(prompt), "You are a worker agent") && workdir != "" {
		if f, err := os.OpenFile(filepath.Join(workdir, "fake-work.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString("written by the fake worker\n")
			f.Close()
		}
	}
	fmt.Println("fake report: investigated the code")
	fmt.Println("fake report: found nothing surprising")
	switch s := os.Getenv("BATON_FAKE_STATUS"); s {
	case "":
		fmt.Println("STATUS: done")
	case "none":
		// no STATUS line
	default:
		fmt.Println(s)
	}
	code := 0
	if s := os.Getenv("BATON_FAKE_EXIT"); s != "" {
		code, _ = strconv.Atoi(s)
	}
	if code != 0 {
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(os.Stderr, "fake error line %d\n", i)
		}
	}
	if s := os.Getenv("BATON_FAKE_SLEEP_AFTER"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			time.Sleep(time.Duration(n) * time.Second)
		}
	}
	return code
}

// setup points the state, config and home dirs at temp dirs, configures one worker whose
// command is this test binary, enables the fake vibe, and replaces the sandbox with a
// pass-through.
func setup(t *testing.T) string { return setupCLI(t, "mistral", "vibe") }

// setupCLI is setup for a worker named name whose cli is cli; the test binary plays that
// CLI.
func setupCLI(t *testing.T, name, cli string) (stateDir string) {
	t.Helper()
	stateDir = t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	switch cli {
	case "vibe":
		t.Setenv("BATON_FAKE_VIBE", "1")
	case "claude":
		t.Setenv("BATON_FAKE_CLAUDE", "1")
	}
	cfgDir := filepath.Join(configHome, "baton")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toml := fmt.Sprintf("[[worker]]\nname = %q\ncli = %q\ncommand = %q\nparallel = 2\n", name, cli, os.Args[0])
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw, extraRW []string, setEnv map[string]string, bus bool, argv []string) ([]string, []string, func(), error) {
		env := os.Environ()
		for k, v := range setEnv {
			env = append(env, k+"="+v)
		}
		return argv, env, func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old })
	return stateDir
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
	for _, want := range []string{"--disabled-tools", "edit", "write_file", "--add-dir", resolvedDir, "--prompt-file", "--workdir", "--trust", "--output", "text", "--max-turns", "60"} {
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
	for _, want := range []string{"-p", "--output-format", "json", "--no-session-persistence", "--permission-mode", "bypassPermissions", "--max-turns", "60", "--disallowedTools", "Edit,Write,NotebookEdit", "--add-dir", resolvedDir} {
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
		if res := loadResult(t, state, runID(t, state)); res["status"] != "done, hit the time limit" {
			t.Errorf("result: %v", res)
		}
	})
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
	sandboxCommand = func(workdir string, rw, extraRW []string, setEnv map[string]string, bus bool, argv []string) ([]string, []string, func(), error) {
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
