package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestExploreOpencodeEndToEnd runs explore through the fake opencode: the prompt goes on
// stdin, the outcome is parsed from the JSON event lines (the report is the text parts of
// the last message that has any, the usage sums over the step_finish events), read-only
// runs take --agent plan, and the worker's extra args reach the argv last.
func TestExploreOpencodeEndToEnd(t *testing.T) {
	state := setupWorker(t, "opencode", "opencode", 2, []string{"--title", "baton"})
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore the code\nWhat does it do?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir, "--add-dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "opencode"`, "--- opencode's report ---", "fake opencode report: investigated"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	usage, ok := res["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(9818+100+500+50) || usage["cached_input_tokens"] != float64(100+50) ||
		usage["output_tokens"] != float64(32+0+10+5) || usage["cost_usd"] != 0.75 || usage["stop_reason"] != "stop" {
		t.Errorf("usage: %v", res["usage"])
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
	for _, want := range []string{"run", "--standalone", "--format", "json", "--auto", "--agent", "plan"} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %q: %q", want, argv)
		}
	}
	// the worker's args come last
	if len(argv) < 2 || argv[len(argv)-2] != "--title" || argv[len(argv)-1] != "baton" {
		t.Errorf("args not last: %q", argv)
	}
	// opencode has no turn, token or time limit flags, no add-dir flag (bubblewrap leaves
	// the extra dirs readable), and the prompt is not an argv flag
	for _, bad := range []string{"--prompt-file", "--max-turns", "--max-tokens", "--time-limit", "--add-dir"} {
		if slices.Contains(argv, bad) {
			t.Errorf("argv has %q: %q", bad, argv)
		}
	}
	// report.md holds the text parts, not the raw JSON lines; stdout-1.log keeps the raw
	// stdout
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
	if !strings.Contains(string(raw), `"type":"step_finish"`) {
		t.Errorf("stdout-1.log:\n%s", raw)
	}
}
