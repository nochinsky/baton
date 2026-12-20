package adapter

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

func TestStatusParsing(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		code      int
		out       string
		want      types.Status
		wantLimit bool
	}{
		{"status done", 0, "report\nSTATUS: done\n", types.StatusDone, false},
		{"status partial bold", 0, "report\n**STATUS:** partial\n", types.StatusPartial, false},
		{"status blocked lowercase", 0, "status: blocked", types.StatusBlocked, false},
		{"status bold value", 0, "STATUS: **done**", types.StatusDone, false},
		{"last status wins", 0, "STATUS: done\nmore\nSTATUS: partial\n", types.StatusPartial, false},
		{"no status exit 0", 0, "just a report\n", types.StatusUnknown, false},
		{"no status exit 1", 1, "just a report\n", types.StatusFailed, false},
		{"empty report exit 0", 0, "", types.StatusFailed, false},
		{"exit 3 with status", 3, "report\nSTATUS: done\n", types.StatusDone, true},
		{"exit 3 no status", 3, "report\n", types.StatusTimedOut, false},
		{"exit 3 empty report", 3, "", types.StatusTimedOut, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oc := (vibe{}).ParseOutcome(tc.code, tc.out, dir, stderr)
			if oc.Status != tc.want || oc.HitTimeLimit != tc.wantLimit {
				t.Errorf("status %q hitTimeLimit %v, want %q %v", oc.Status, oc.HitTimeLimit, tc.want, tc.wantLimit)
			}
		})
	}
}

func TestFailureErrorIsStderrTail(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("l1\nl2\nl3\nl4\nl5\nl6\nl7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oc := (vibe{}).ParseOutcome(1, "some report\n", dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	if oc.Error != "l3 | l4 | l5 | l6 | l7" {
		t.Errorf("error %q", oc.Error)
	}
	// a run with a STATUS line is not a failure even at exit 1, as run_vibe computed it
	oc = (vibe{}).ParseOutcome(1, "report\nSTATUS: done\n", dir, stderr)
	if oc.Status != types.StatusDone || oc.Error != "" {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
	}
}

func TestUsage(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(dir, "export")
	if err := os.MkdirAll(filepath.Join(exp, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	exportJSON := filepath.Join(exp, "sub", "export.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(exportJSON, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// a normal export, nested under the output dir
	write(`{"usage": {"input_tokens": 10, "cached_input_tokens": 2, "output_tokens": 5}, "stop_reason": "end_turn"}`)
	oc := (vibe{}).ParseOutcome(0, "r\nSTATUS: done\n", exp, stderr)
	if oc.Usage == nil || oc.Usage.InputTokens == nil || *oc.Usage.InputTokens != 10 ||
		oc.Usage.CachedInputTokens == nil || *oc.Usage.CachedInputTokens != 2 ||
		oc.Usage.OutputTokens == nil || *oc.Usage.OutputTokens != 5 ||
		oc.Usage.StopReason != "end_turn" {
		t.Errorf("usage: %+v", oc.Usage)
	}
	// "usage": null, as a run that never started has; stop_reason falls back to outcome
	write(`{"usage": null, "outcome": "config_error"}`)
	oc = (vibe{}).ParseOutcome(0, "r\nSTATUS: done\n", exp, stderr)
	if oc.Usage == nil || oc.Usage.InputTokens != nil || oc.Usage.StopReason != "config_error" {
		t.Errorf("usage null: %+v", oc.Usage)
	}
	// bad JSON is skipped, leaving the usage empty
	write(`not json`)
	oc = (vibe{}).ParseOutcome(0, "r\nSTATUS: done\n", exp, stderr)
	if oc.Usage != nil {
		t.Errorf("bad json: %+v", oc.Usage)
	}
	// not an object either
	write(`[1, 2]`)
	oc = (vibe{}).ParseOutcome(0, "r\nSTATUS: done\n", exp, stderr)
	if oc.Usage != nil {
		t.Errorf("non-dict json: %+v", oc.Usage)
	}
	// no export dir at all
	oc = (vibe{}).ParseOutcome(0, "r\nSTATUS: done\n", filepath.Join(dir, "missing"), stderr)
	if oc.Usage != nil {
		t.Errorf("no export: %+v", oc.Usage)
	}
}

func TestTransient(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	keyring := "Can't read your Mistral sign-in from the credential store (The OS keyring has not answered for OIDC credentials)\n"
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(stderr, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the keyring timeout on a failed run is transient
	write(keyring)
	oc := (vibe{}).ParseOutcome(1, "", dir, stderr)
	if oc.Status != types.StatusFailed || !oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	// any other failure is not
	write("some other error\n")
	oc = (vibe{}).ParseOutcome(1, "", dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	// a run with a STATUS line did not fail, keyring message or not
	write(keyring)
	oc = (vibe{}).ParseOutcome(1, "report\nSTATUS: done\n", dir, stderr)
	if oc.Status != types.StatusDone || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	// the message counts anywhere in stderr, not just in the 5-line error tail
	write(keyring + "l2\nl3\nl4\nl5\nl6\nl7\n")
	oc = (vibe{}).ParseOutcome(1, "", dir, stderr)
	if !oc.Transient {
		t.Errorf("transient false, error %q", oc.Error)
	}
	if oc.Error != "l3 | l4 | l5 | l6 | l7" {
		t.Errorf("error %q", oc.Error)
	}
}

func TestArgv(t *testing.T) {
	got, stdin := (vibe{}).Argv(Run{
		PromptFile: "/p/prompt-1.md", Workdir: "/w", ReadOnly: true,
		MaxTurns: 60, MaxTokens: 1500000, TimeLimit: 540,
		OutputDir: "/p/export-1", AddDirs: []string{"/extra"},
		Model: "m", Thinking: "high",
	})
	if stdin {
		t.Errorf("vibe takes the prompt in --prompt-file, not on stdin")
	}
	want := []string{
		"--prompt-file", "/p/prompt-1.md",
		"--workdir", "/w",
		"--trust",
		"--max-turns", "60",
		"--max-tokens", "1500000",
		"--time-limit", "540",
		"--output", "text",
		"--output-dir", "/p/export-1",
		"--disabled-tools", "edit", "--disabled-tools", "write_file",
		"--add-dir", "/extra",
		"--model", "m",
		"--thinking", "high",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n got %q\nwant %q", got, want)
	}
	// write mode: no disabled tools, no add-dir, no model/thinking when empty
	got, _ = (vibe{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o"})
	for _, bad := range []string{"--disabled-tools", "--add-dir", "--model", "--thinking"} {
		if slices.Contains(got, bad) {
			t.Errorf("write argv has %s: %q", bad, got)
		}
	}
	// thinking "off" is passed through as written (vibe has an off value, unlike
	// claude's --effort), and the worker's args are appended last
	got, _ = (vibe{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o", Thinking: "off", Args: []string{"--extra", "x"}})
	if !slices.Contains(got, "off") {
		t.Errorf("thinking off not passed through: %q", got)
	}
	if len(got) < 2 || got[len(got)-2] != "--extra" || got[len(got)-1] != "x" {
		t.Errorf("args not appended last: %q", got)
	}
}

func TestSandboxNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	needs, err := (vibe{}).Sandbox(Run{OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(needs.RW) != 1 || needs.RW[0] != filepath.Join(home, ".vibe", "logs") {
		t.Fatalf("rw: %v", needs.RW)
	}
	if info, err := os.Stat(needs.RW[0]); err != nil || !info.IsDir() {
		t.Errorf("logs dir not created: %v", err)
	}
	if needs.Env["VIBE_SESSION_LOGGING__ENABLED"] != "false" {
		t.Errorf("env: %v", needs.Env)
	}
	if !needs.Bus {
		t.Error("vibe needs the session bus: its Mistral sign-in is in the keyring")
	}
	if len(needs.Mounts) != 0 {
		t.Errorf("mounts: %v", needs.Mounts)
	}
	if (vibe{}).Name() != "vibe" {
		t.Errorf("name: %q", (vibe{}).Name())
	}
	if _, err := For("vibe"); err != nil {
		t.Errorf("For(vibe): %v", err)
	}
	if _, err := For("nope"); err == nil {
		t.Error("For(nope): expected an error")
	}
}
