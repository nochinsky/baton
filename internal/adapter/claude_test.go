package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

func TestClaudeArgv(t *testing.T) {
	got, stdin := (claude{}).Argv(Run{
		PromptFile: "/p/prompt-1.md", Workdir: "/w", ReadOnly: true,
		MaxTurns: 60, MaxTokens: 1500000, TimeLimit: 540,
		OutputDir: "/p/export-1", AddDirs: []string{"/extra"},
		Model: "sonnet", Thinking: "high",
	})
	if !stdin {
		t.Errorf("claude takes the prompt on stdin")
	}
	want := []string{
		"-p",
		"--output-format", "json",
		"--no-session-persistence",
		"--settings", `{"disableAllHooks":true}`,
		"--permission-mode", "bypassPermissions",
		"--max-turns", "60",
		"--disallowedTools", "Edit,Write,NotebookEdit",
		"--add-dir", "/extra",
		"--model", "sonnet",
		"--effort", "high",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n got %q\nwant %q", got, want)
	}
	// write mode: no disallowed tools, no add-dir, no model/effort when empty; no
	// max-tokens, time-limit, workdir or output-dir flags (baton sets the cwd and
	// enforces the time limit itself)
	got, stdin = (claude{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o"})
	if !stdin {
		t.Errorf("claude takes the prompt on stdin")
	}
	for _, bad := range []string{"--disallowedTools", "--add-dir", "--model", "--effort", "--max-tokens", "--time-limit", "--workdir", "--output-dir", "--prompt-file"} {
		if slices.Contains(got, bad) {
			t.Errorf("write argv has %s: %q", bad, got)
		}
	}
	// thinking "off" means no --effort flag: Claude Code's --effort has no off value
	// (vibe's --thinking does, and passes it through)
	got, _ = (claude{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o", Thinking: "off"})
	if slices.Contains(got, "--effort") {
		t.Errorf("thinking off passed --effort: %q", got)
	}
	// the worker's extra args are appended last, after baton's own flags
	got, _ = (claude{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o", Args: []string{"--extra", "x"}})
	if len(got) < 2 || got[len(got)-2] != "--extra" || got[len(got)-1] != "x" {
		t.Errorf("args not appended last: %q", got)
	}
}

// claudeJSON builds the stdout of a claude run.
func claudeJSON(result string, mutate func(map[string]any)) string {
	e := map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "api_error_status": nil,
		"num_turns": 4, "result": result,
		"stop_reason": "end_turn", "terminal_reason": "completed",
		"total_cost_usd": 0.00069,
		"usage": map[string]any{
			"input_tokens": 2, "cache_creation_input_tokens": 3,
			"cache_read_input_tokens": 11787, "output_tokens": 10,
		},
	}
	if mutate != nil {
		mutate(e)
	}
	data, _ := json.Marshal(e)
	return string(data)
}

func TestClaudeOutcomeSuccess(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("warmup line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// success with a STATUS line: the report is the result field, the status from it
	out := claudeJSON("the report\nSTATUS: done", nil)
	oc := (claude{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Report != "the report\nSTATUS: done" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	if oc.Error != "" || oc.Transient {
		t.Errorf("error %q transient %v", oc.Error, oc.Transient)
	}
	// usage: input sums the cache tokens, cached is the read tokens, cost and the
	// terminal reason come along
	u := oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 2+3+11787 ||
		u.CachedInputTokens == nil || *u.CachedInputTokens != 11787 ||
		u.OutputTokens == nil || *u.OutputTokens != 10 ||
		u.CostUSD == nil || *u.CostUSD != 0.00069 || u.StopReason != "completed" {
		t.Errorf("usage: %+v", u)
	}
	// success without a STATUS line is unknown
	out = claudeJSON("just a report", nil)
	oc = (claude{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusUnknown {
		t.Errorf("status %q", oc.Status)
	}
	// no terminal reason: the stop reason falls back
	out = claudeJSON("r\nSTATUS: partial", func(e map[string]any) { e["terminal_reason"] = "" })
	oc = (claude{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusPartial || oc.Usage == nil || oc.Usage.StopReason != "end_turn" {
		t.Errorf("status %q usage %+v", oc.Status, oc.Usage)
	}
}

func TestClaudeOutcomeFailed(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(stderr, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("l1\nl2\nl3\nl4\nl5\nl6\n")
	// is_error with api_error_status 529: failed and transient (overloaded)
	out := claudeJSON("", func(e map[string]any) {
		e["is_error"] = true
		e["subtype"] = "error_api"
		e["api_error_status"] = 529
	})
	oc := (claude{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed || !oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	for _, want := range []string{"error_api", "529", "l2 | l3 | l4 | l5 | l6"} {
		if !strings.Contains(oc.Error, want) {
			t.Errorf("error %q lacks %q", oc.Error, want)
		}
	}
	// 429 is quota, not transient
	out = claudeJSON("", func(e map[string]any) {
		e["is_error"] = true
		e["subtype"] = "error_api"
		e["api_error_status"] = 429
	})
	oc = (claude{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	// a non-zero exit code fails the run even when the JSON says success
	out = claudeJSON("the report\nSTATUS: done", nil)
	oc = (claude{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	// stdout that isn't the JSON: failed, the error from stderr
	oc = (claude{}).ParseOutcome(1, "not json at all", dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	if oc.Error != "l2 | l3 | l4 | l5 | l6" {
		t.Errorf("error %q", oc.Error)
	}
	if oc.Report != "" || oc.Usage != nil {
		t.Errorf("report %q usage %+v", oc.Report, oc.Usage)
	}
	// "null" is not the result object either
	oc = (claude{}).ParseOutcome(0, "null", dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
}

func TestClaudeSandboxNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	needs, err := (claude{}).Sandbox(Run{OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(needs.RW) != 1 || needs.RW[0] != filepath.Join(home, ".claude", ".credentials.json") {
		t.Fatalf("rw: %v", needs.RW)
	}
	// the credentials file is not created: a missing one is skipped by the sandbox
	if _, err := os.Stat(needs.RW[0]); !os.IsNotExist(err) {
		t.Errorf("credentials file created: %v", err)
	}
	if needs.Env["MISTRAL_AUTOREVIEW"] != "0" {
		t.Errorf("env: %v", needs.Env)
	}
	if needs.Bus {
		t.Error("claude must not get the session bus: it would reach the unlocked keyring")
	}
	if len(needs.Mounts) != 0 {
		t.Errorf("mounts: %v", needs.Mounts)
	}
	if (claude{}).Name() != "claude" {
		t.Errorf("name: %q", (claude{}).Name())
	}
	if _, err := For("claude"); err != nil {
		t.Errorf("For(claude): %v", err)
	}
}

// TestClaudeLead is milestone 5: the lead's claude argv carries the guide in
// --append-system-prompt, then the worker's model, thinking and args.
func TestClaudeLead(t *testing.T) {
	argv, env, err := (claude{}).Lead(LeadRun{
		GuideFile: "/d/guide.md", GuideText: "GUIDE", Dir: "/d",
		Model: "sonnet", Thinking: "high", Args: []string{"--extra", "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--append-system-prompt", "GUIDE", "--model", "sonnet", "--effort", "high", "--extra", "x"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv:\n got %q\nwant %q", argv, want)
	}
	if len(env) != 0 {
		t.Errorf("env: %v", env)
	}
	// thinking "off" means no --effort flag, as in Argv; no model flag when empty
	argv, _, err = (claude{}).Lead(LeadRun{GuideText: "GUIDE", Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"--append-system-prompt", "GUIDE"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("off argv:\n got %q\nwant %q", argv, want)
	}
}
