package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestExploreCodexEndToEnd runs explore through the fake codex: the prompt goes on
// stdin (the trailing "-" makes codex read it), the outcome is parsed from the JSON
// event lines, and the worker's extra args reach the argv just before the "-".
func TestExploreCodexEndToEnd(t *testing.T) {
	state := setupWorker(t, "codex", "codex", 2, []string{"-p", "local"})
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore the code\nWhat does it do?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", dir, "--add-dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "codex"`, "--- codex's report ---", "fake codex report: investigated"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	usage, ok := res["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(12065) || usage["cached_input_tokens"] != float64(7988) ||
		usage["output_tokens"] != float64(1626) || usage["stop_reason"] != "completed" {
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
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-C", resolvedDir, "--add-dir", resolvedDir, "-"} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %q: %q", want, argv)
		}
	}
	// the worker's args sit just before the trailing "-"
	if len(argv) < 3 || argv[len(argv)-1] != "-" || argv[len(argv)-3] != "-p" || argv[len(argv)-2] != "local" {
		t.Errorf("args not placed before the trailing -: %q", argv)
	}
	// codex has no turn or token limit flags, and the prompt is not an argv flag
	for _, bad := range []string{"--prompt-file", "--max-turns", "--max-tokens", "--time-limit"} {
		if slices.Contains(argv, bad) {
			t.Errorf("argv has %q: %q", bad, argv)
		}
	}
	// report.md holds the agent message text, not the raw JSON lines; stdout-1.log
	// keeps the raw stdout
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
	if !strings.Contains(string(raw), `"type":"turn.completed"`) {
		t.Errorf("stdout-1.log:\n%s", raw)
	}
}
