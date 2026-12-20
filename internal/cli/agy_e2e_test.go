package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestExploreAgyEndToEnd runs explore through the fake agy: the prompt reaches the
// worker as a -p= pointer naming the run's prompt file (which the fake reads), plan
// mode is on for the read-only run, and the outcome is parsed from the single JSON
// object on stdout.
func TestExploreAgyEndToEnd(t *testing.T) {
	state := setupWorker(t, "agy", "agy", 2, []string{"--agent", "fast"})
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore the code\nWhat does it do?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir, "--add-dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "agy"`, "--- agy's report ---", "fake agy report: investigated"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	usage, ok := res["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(12070+4) || usage["cached_input_tokens"] != float64(4) ||
		usage["output_tokens"] != float64(36+29) || usage["stop_reason"] != "success" {
		t.Errorf("usage: %v", res["usage"])
	}
	// the fake read the prompt file the -p= pointer named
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
	for _, want := range []string{"--output-format", "json", "--no-server", "--dangerously-skip-permissions", "--mode", "plan", "--add-dir", resolvedDir} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %q: %q", want, argv)
		}
	}
	// the -p= pointer names the run's prompt file and is the last argument
	pointer := "-p=Your task is in the file " + filepath.Join(state, "baton", "runs", id, "prompt-1.md") + ". Read it first and follow it exactly."
	if len(argv) == 0 || argv[len(argv)-1] != pointer {
		t.Errorf("last argv entry %q, want %q", argv[len(argv)-1], pointer)
	}
	// the worker's args sit just before the -p= pointer
	if len(argv) < 3 || argv[len(argv)-3] != "--agent" || argv[len(argv)-2] != "fast" {
		t.Errorf("args not placed before the -p= pointer: %q", argv)
	}
	// agy has no turn or token limit flags, and baton's own time limit is used
	for _, bad := range []string{"--max-turns", "--max-tokens", "--time-limit", "--print-timeout"} {
		if slices.Contains(argv, bad) {
			t.Errorf("argv has %q: %q", bad, argv)
		}
	}
	// report.md holds the response field, not the raw JSON stdout; stdout-1.log keeps
	// the raw stdout
	report, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(report), `"status"`) || !strings.Contains(string(report), "STATUS: done") {
		t.Errorf("report.md:\n%s", report)
	}
	raw, err := os.ReadFile(filepath.Join(state, "baton", "runs", id, "stdout-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"status":"SUCCESS"`) {
		t.Errorf("stdout-1.log:\n%s", raw)
	}
}
