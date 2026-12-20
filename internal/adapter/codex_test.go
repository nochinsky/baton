package adapter

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/nochinsky/baton/internal/types"
)

func TestCodexArgv(t *testing.T) {
	// read-only, with model, thinking, add-dir and the worker's args (a profile)
	got, stdin := (codex{}).Argv(Run{
		PromptFile: "/p/prompt-1.md", Workdir: "/w", ReadOnly: true,
		MaxTurns: 60, MaxTokens: 1500000, TimeLimit: 540,
		OutputDir: "/p/export-1", AddDirs: []string{"/extra"},
		Model: "o3", Thinking: "high", Args: []string{"-p", "local"},
	})
	if !stdin {
		t.Errorf("codex takes the prompt on stdin (the trailing -)")
	}
	want := []string{
		"exec",
		"--json",
		"--ephemeral",
		"--skip-git-repo-check",
		"--dangerously-bypass-approvals-and-sandbox",
		"-c", `approval_policy="never"`,
		"-C", "/w",
		"-m", "o3",
		"-c", `model_reasoning_effort="high"`,
		"--add-dir", "/extra",
		"-p", "local", // the worker's args, just before the trailing -
		"-",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n got %q\nwant %q", got, want)
	}
	// write mode: no add-dir, no model/effort when empty; no turn or token limit flags
	// exist, so MaxTurns and MaxTokens are ignored (the time limit is baton's)
	got, stdin = (codex{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o"})
	if !stdin {
		t.Errorf("codex takes the prompt on stdin")
	}
	want = []string{
		"exec",
		"--json",
		"--ephemeral",
		"--skip-git-repo-check",
		"--dangerously-bypass-approvals-and-sandbox",
		"-c", `approval_policy="never"`,
		"-C", "w",
		"-",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("write argv:\n got %q\nwant %q", got, want)
	}
	for _, bad := range []string{"--add-dir", "-m", "--max-turns", "--max-tokens", "--time-limit", "--prompt-file"} {
		if slices.Contains(got, bad) {
			t.Errorf("write argv has %s: %q", bad, got)
		}
	}
	// thinking "off" means no model_reasoning_effort override
	got, _ = (codex{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o", Thinking: "off"})
	for _, a := range got {
		if strings.Contains(a, "model_reasoning_effort") {
			t.Errorf("thinking off passed model_reasoning_effort: %q", got)
		}
	}
}

func TestCodexSandboxNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	out := t.TempDir()
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"config.toml", "local.config.toml", "AGENTS.md", "auth.json", "other.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	needs, err := (codex{}).Sandbox(Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	// a private writable home per run, under the run's export dir
	codexHome := filepath.Join(out, "codex-home")
	if needs.Env["CODEX_HOME"] != codexHome {
		t.Errorf("CODEX_HOME: %v", needs.Env)
	}
	if info, err := os.Stat(codexHome); err != nil || !info.IsDir() {
		t.Errorf("codex-home not created: %v", err)
	}
	if len(needs.RW) != 0 {
		t.Errorf("rw: %v", needs.RW)
	}
	if needs.Bus {
		t.Error("codex must not get the session bus")
	}
	// config.toml, the profile and AGENTS.md mount read-only, auth.json read-write;
	// other.txt is not mounted
	want := []Mount{
		{Src: filepath.Join(dir, "config.toml"), Dst: filepath.Join(codexHome, "config.toml")},
		{Src: filepath.Join(dir, "local.config.toml"), Dst: filepath.Join(codexHome, "local.config.toml")},
		{Src: filepath.Join(dir, "AGENTS.md"), Dst: filepath.Join(codexHome, "AGENTS.md")},
		{Src: filepath.Join(dir, "auth.json"), Dst: filepath.Join(codexHome, "auth.json"), RW: true},
	}
	if !reflect.DeepEqual(needs.Mounts, want) {
		t.Errorf("mounts:\n got %+v\nwant %+v", needs.Mounts, want)
	}
	// the user's real ~/.codex is not among the writable paths
	for _, m := range needs.Mounts {
		if m.RW && m.Src != filepath.Join(dir, "auth.json") {
			t.Errorf("unexpected writable mount: %+v", m)
		}
	}
	// without a ~/.codex there is nothing to mount, but the private home is still created
	empty := t.TempDir()
	t.Setenv("HOME", empty)
	out2 := t.TempDir()
	needs, err = (codex{}).Sandbox(Run{OutputDir: out2})
	if err != nil {
		t.Fatal(err)
	}
	if len(needs.Mounts) != 0 {
		t.Errorf("mounts without ~/.codex: %+v", needs.Mounts)
	}
	if needs.Env["CODEX_HOME"] != filepath.Join(out2, "codex-home") {
		t.Errorf("CODEX_HOME: %v", needs.Env)
	}
	if info, err := os.Stat(filepath.Join(out2, "codex-home")); err != nil || !info.IsDir() {
		t.Errorf("codex-home not created: %v", err)
	}
	// without auth.json it is not mounted (a ChatGPT sign-in refreshes its token there)
	t.Setenv("HOME", home)
	if err := os.Remove(filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	needs, err = (codex{}).Sandbox(Run{OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range needs.Mounts {
		if filepath.Base(m.Src) == "auth.json" {
			t.Errorf("auth.json mounted though missing: %+v", m)
		}
	}
	if len(needs.Mounts) != 3 {
		t.Errorf("mounts without auth.json: %+v", needs.Mounts)
	}
	if (codex{}).Name() != "codex" {
		t.Errorf("name: %q", (codex{}).Name())
	}
	if _, err := For("codex"); err != nil {
		t.Errorf("For(codex): %v", err)
	}
}

// codexLines joins JSON event lines into a codex stdout.
func codexLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

const codexUsageLine = `{"type":"turn.completed","usage":{"input_tokens":12065,"cached_input_tokens":7988,"cache_write_input_tokens":0,"output_tokens":1626,"reasoning_output_tokens":300}}`

func TestCodexOutcomeSuccess(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("warmup line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// success with a STATUS line: the report is the last agent_message's text
	out := codexLines(
		`{"type":"thread.started","thread_id":"thread-1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"ls"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"the report\nSTATUS: done"}}`,
		codexUsageLine,
	)
	oc := (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Report != "the report\nSTATUS: done" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	if oc.Error != "" || oc.Transient {
		t.Errorf("error %q transient %v", oc.Error, oc.Transient)
	}
	// usage: output tokens include the reasoning tokens; the stop reason is "completed"
	u := oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 12065 ||
		u.CachedInputTokens == nil || *u.CachedInputTokens != 7988 ||
		u.OutputTokens == nil || *u.OutputTokens != 1626+300 ||
		u.StopReason != "completed" {
		t.Errorf("usage: %+v", u)
	}
	// success without a STATUS line is unknown
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"just a report"}}`,
		codexUsageLine,
	)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusUnknown {
		t.Errorf("status %q", oc.Status)
	}
	// the last agent_message and the last turn.completed win
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"first"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"second\nSTATUS: partial"}}`,
		codexUsageLine,
	)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusPartial || oc.Report != "second\nSTATUS: partial" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	if oc.Usage == nil || oc.Usage.InputTokens == nil || *oc.Usage.InputTokens != 12065 {
		t.Errorf("usage: %+v", oc.Usage)
	}
	// a warning item (e.g. a deprecated flag) is not a failure
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_0","type":"error","message":"deprecated flag","severity":"warning"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"r\nSTATUS: done"}}`,
		codexUsageLine,
	)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Error != "" {
		t.Errorf("warning item: status %q error %q", oc.Status, oc.Error)
	}
}

func TestCodexOutcomeFailed(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(stderr, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("l1\nl2\nl3\nl4\nl5\nl6\n")
	// turn.failed: failed, the error is its message plus the last 5 stderr lines
	out := codexLines(
		`{"type":"turn.started"}`,
		`{"type":"turn.failed","error":{"message":"stream disconnected"}}`,
	)
	oc := (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	for _, want := range []string{"stream disconnected", "l2 | l3 | l4 | l5 | l6"} {
		if !strings.Contains(oc.Error, want) {
			t.Errorf("error %q lacks %q", oc.Error, want)
		}
	}
	// a top-level error event fails the run too
	out = codexLines(`{"type":"error","message":"bad request"}`)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed || !strings.Contains(oc.Error, "bad request") {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
	}
	// no turn.completed: failed even at exit 0 with a report
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"r\nSTATUS: done"}}`,
	)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	// a non-zero exit code fails the run even when the events say success
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"r\nSTATUS: done"}}`,
		codexUsageLine,
	)
	oc = (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	// an item error that is not a warning is a failure
	out = codexLines(
		`{"type":"item.completed","item":{"id":"item_0","type":"error","message":"tool failed","severity":"error"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"r\nSTATUS: done"}}`,
		codexUsageLine,
	)
	oc = (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed || !strings.Contains(oc.Error, "tool failed") {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
	}
	// not JSON lines at all: no turn.completed, so failed; lenient, no crash
	oc = (codex{}).ParseOutcome(0, "not json\n", dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
}

func TestCodexTransient(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		msg  string
		want bool
	}{
		{"Overloaded", true}, // case-insensitive
		{"HTTP 500: internal error", true},
		{"HTTP 502: bad gateway", true},
		{"HTTP 503: unavailable", true},
		{"HTTP 529: overloaded", true},
		{"error 1500 widgets", false}, // the space keeps 1500 from matching " 500"
		{"429 too many requests", false},
		{"rate limit exceeded", false},
		{"quota exceeded", false},
		{"stream disconnected", false},
	} {
		out := codexLines(`{"type":"turn.failed","error":{"message":` + strconv.Quote(tc.msg) + `}}`)
		oc := (codex{}).ParseOutcome(1, out, dir, stderr)
		if oc.Status != types.StatusFailed {
			t.Errorf("%q: status %q", tc.msg, oc.Status)
		}
		if oc.Transient != tc.want {
			t.Errorf("%q: transient %v, want %v", tc.msg, oc.Transient, tc.want)
		}
	}
}

// TestCodexLead is milestone 5: the lead's codex argv carries the guide as
// developer_instructions, quoted as a TOML basic string.
func TestCodexLead(t *testing.T) {
	argv, env, err := (codex{}).Lead(LeadRun{
		GuideFile: "/d/guide.md", GuideText: "GUIDE", Dir: "/d",
		Model: "o3", Thinking: "high", Args: []string{"-p", "local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-c", `developer_instructions="GUIDE"`, "-m", "o3", "-c", `model_reasoning_effort="high"`, "-p", "local"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv:\n got %q\nwant %q", argv, want)
	}
	if len(env) != 0 {
		t.Errorf("env: %v", env)
	}
	// thinking "off" means no model_reasoning_effort override, as in Argv
	argv, _, err = (codex{}).Lead(LeadRun{GuideText: "GUIDE", Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"-c", `developer_instructions="GUIDE"`}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("off argv:\n got %q\nwant %q", argv, want)
	}
}

// TestCodexLeadQuotingRoundTrips is milestone 5: the TOML basic string codex's Lead
// puts in developer_instructions decodes back to the exact guide text — quotes,
// backslashes, newlines and <>& included — and <, >, & are not \u-escaped.
func TestCodexLeadQuotingRoundTrips(t *testing.T) {
	guide := "line one\nline \"two\" with a \\ backslash and <tags> & \"quotes\"\nthird line\n"
	argv, _, err := (codex{}).Lead(LeadRun{GuideText: guide})
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 2 || argv[0] != "-c" || !strings.HasPrefix(argv[1], "developer_instructions=") {
		t.Fatalf("argv: %q", argv)
	}
	quoted := strings.TrimPrefix(argv[1], "developer_instructions=")
	for _, raw := range []string{"<", ">", "&"} {
		if !strings.Contains(quoted, raw) {
			t.Errorf("quoted string \\u-escapes %q: %s", raw, quoted)
		}
	}
	var doc struct {
		DeveloperInstructions string `toml:"developer_instructions"`
	}
	if _, err := toml.Decode("developer_instructions = "+quoted, &doc); err != nil {
		t.Fatalf("the quoted string is not valid TOML: %v\n%s", err, quoted)
	}
	if doc.DeveloperInstructions != guide {
		t.Errorf("round trip:\n got %q\nwant %q", doc.DeveloperInstructions, guide)
	}
}
