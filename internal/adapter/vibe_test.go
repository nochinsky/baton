package adapter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/BurntSushi/toml"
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
		wantLimit string
	}{
		{"status done", 0, "report\nSTATUS: done\n", types.StatusDone, ""},
		{"status partial bold", 0, "report\n**STATUS:** partial\n", types.StatusPartial, ""},
		{"status blocked lowercase", 0, "status: blocked", types.StatusBlocked, ""},
		{"status bold value", 0, "STATUS: **done**", types.StatusDone, ""},
		{"status done with final period", 0, "report\nSTATUS: done.\n", types.StatusDone, ""},
		{"status bold with final period", 0, "report\n**STATUS: done**.\n", types.StatusDone, ""},
		{"status done-ish is not done", 0, "report\nSTATUS: done-ish\n", types.StatusUnknown, ""},
		{"status done extra word is not done", 0, "report\nSTATUS: done deal\n", types.StatusUnknown, ""},
		{"last status wins", 0, "STATUS: done\nmore\nSTATUS: partial\n", types.StatusPartial, ""},
		{"no status exit 0", 0, "just a report\n", types.StatusUnknown, ""},
		{"no status exit 1", 1, "just a report\n", types.StatusFailed, ""},
		{"empty report exit 0", 0, "", types.StatusFailed, ""},
		{"exit 3 with status", 3, "report\nSTATUS: done\n", types.StatusDone, types.LimitTime},
		{"exit 3 no status", 3, "report\n", types.StatusTimedOut, types.LimitTime},
		{"exit 3 empty report", 3, "", types.StatusTimedOut, types.LimitTime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oc := (vibe{}).ParseOutcome(tc.code, tc.out, dir, stderr)
			if oc.Status != tc.want || oc.Limit != tc.wantLimit {
				t.Errorf("status %q limit %q, want %q %q", oc.Status, oc.Limit, tc.want, tc.wantLimit)
			}
		})
	}
}

// TestVibeLimitOutcome is robustness C2 item 7: vibe exits 3 for any of its limits, so
// which limit was hit is read from the export's outcome — time_limit, token_limit,
// turn_limit — and recorded; an outcome that names no limit (or no export) falls back
// to the old assumption, the time limit.
func TestVibeLimitOutcome(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(dir, "export")
	if err := os.MkdirAll(exp, 0o755); err != nil {
		t.Fatal(err)
	}
	exportJSON := filepath.Join(exp, "export.json")
	write := func(outcome string) {
		t.Helper()
		if outcome == "" {
			os.Remove(exportJSON) // no export at all
			return
		}
		text := fmt.Sprintf(`{"usage": null, "outcome": %q}`, outcome)
		if err := os.WriteFile(exportJSON, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name      string
		outcome   string
		code      int
		out       string
		want      types.Status
		wantLimit string
	}{
		{"time limit, status kept", "time_limit", 3, "r\nSTATUS: partial\n", types.StatusPartial, types.LimitTime},
		{"token limit, status kept", "token_limit", 3, "r\nSTATUS: partial\n", types.StatusPartial, types.LimitTokens},
		{"turn limit, status kept", "turn_limit", 3, "r\nSTATUS: done\n", types.StatusDone, types.LimitTurns},
		{"token limit, no status", "token_limit", 3, "r\n", types.StatusTimedOut, types.LimitTokens},
		{"turn limit, empty report", "turn_limit", 3, "", types.StatusTimedOut, types.LimitTurns},
		{"finished names no limit", "finished", 3, "r\nSTATUS: partial\n", types.StatusPartial, types.LimitTime},
		{"config error names no limit", "config_error", 3, "r\nSTATUS: partial\n", types.StatusPartial, types.LimitTime},
		{"no export at all", "", 3, "r\nSTATUS: partial\n", types.StatusPartial, types.LimitTime},
		{"exit 0 is not a limit exit", "token_limit", 0, "r\nSTATUS: done\n", types.StatusDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(tc.outcome)
			oc := (vibe{}).ParseOutcome(tc.code, tc.out, exp, stderr)
			if oc.Status != tc.want || oc.Limit != tc.wantLimit {
				t.Errorf("status %q limit %q, want %q %q", oc.Status, oc.Limit, tc.want, tc.wantLimit)
			}
		})
	}
}

// TestVibeLimitKeepsStderr: a run that hit one of vibe's limits before reporting a
// status reads "timed out" but keeps stderr's tail as its error, and a quota message
// there still marks the worker spent.
func TestVibeLimitKeepsStderr(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("Stopped: token limit of 100 reached\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oc := (vibe{}).ParseOutcome(3, "half a report\n", dir, stderr)
	if oc.Status != types.StatusTimedOut || oc.Error != "Stopped: token limit of 100 reached" {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
	}
	if err := os.WriteFile(stderr, []byte("Error: out of vibe allowance for this month\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oc = (vibe{}).ParseOutcome(3, "", dir, stderr)
	if oc.Status != types.StatusTimedOut || oc.Spent != types.SpentQuota {
		t.Errorf("status %q spent %q", oc.Status, oc.Spent)
	}
	// a reported status keeps no error: the run itself said how it went
	oc = (vibe{}).ParseOutcome(3, "r\nSTATUS: partial\n", dir, stderr)
	if oc.Status != types.StatusPartial || oc.Error != "" {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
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

// TestVibeLead is milestone 5: the lead's vibe gets a custom agent profile written
// into the private dir, named through VIBE_AGENT_PATHS and selected with --agent.
func TestVibeLead(t *testing.T) {
	dir := t.TempDir()
	guide := "guide line one\nline \"two\" with a \\ backslash and <tags> &\n"
	argv, env, err := (vibe{}).Lead(LeadRun{
		GuideFile: filepath.Join(dir, "guide.md"), GuideText: guide, Dir: dir,
		Model: "m", Thinking: "high", Args: []string{"--extra"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--agent", "baton-lead", "--model", "m", "--thinking", "high", "--extra"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv:\n got %q\nwant %q", argv, want)
	}
	// the env names the profile's directory, JSON-encoded
	var paths []string
	if err := json.Unmarshal([]byte(env["VIBE_AGENT_PATHS"]), &paths); err != nil {
		t.Fatalf("VIBE_AGENT_PATHS is not JSON: %v", err)
	}
	agentsDir := filepath.Join(dir, "agents")
	if !reflect.DeepEqual(paths, []string{agentsDir}) {
		t.Errorf("VIBE_AGENT_PATHS: %v", paths)
	}
	// the profile file decodes as TOML and its instructions are the exact guide text
	data, err := os.ReadFile(filepath.Join(agentsDir, "baton-lead.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var profile struct {
		DisplayName  string `toml:"display_name"`
		Description  string `toml:"description"`
		Instructions string `toml:"instructions"`
	}
	if _, err := toml.Decode(string(data), &profile); err != nil {
		t.Fatalf("profile is not valid TOML: %v\n%s", err, data)
	}
	if profile.DisplayName != "baton lead" {
		t.Errorf("display_name: %q", profile.DisplayName)
	}
	if profile.Description == "" {
		t.Errorf("description is empty")
	}
	if profile.Instructions != guide {
		t.Errorf("instructions:\n got %q\nwant %q", profile.Instructions, guide)
	}
	// thinking "off" means no --thinking flag; no model flag when empty
	argv, _, err = (vibe{}).Lead(LeadRun{GuideText: "GUIDE", Dir: t.TempDir(), Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"--agent", "baton-lead"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("off argv:\n got %q\nwant %q", argv, want)
	}
}
