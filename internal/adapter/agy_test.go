package adapter

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

func TestAgyArgv(t *testing.T) {
	// read-only, with model, effort, add-dir and the worker's args
	got, stdin := (agy{}).Argv(Run{
		PromptFile: "/p/prompt-1.md", Workdir: "/w", ReadOnly: true,
		MaxTurns: 60, MaxTokens: 1500000, TimeLimit: 540,
		OutputDir: "/p/export-1", AddDirs: []string{"/extra"},
		Model: "gemini-3-pro", Thinking: "high", Args: []string{"--agent", "fast"},
	})
	if stdin {
		t.Errorf("agy does not take the prompt on stdin (the -p= pointer names the file)")
	}
	want := []string{
		"--output-format", "json",
		"--no-server",
		"--dangerously-skip-permissions",
		"--mode", "plan",
		"--model", "gemini-3-pro",
		"--effort", "high",
		"--add-dir", "/extra",
		"--agent", "fast", // the worker's args, just before the -p= pointer
		"-p=Your task is in the file /p/prompt-1.md. Read it first and follow it exactly.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n got %q\nwant %q", got, want)
	}
	// write mode: no plan mode, no add-dir, no model/effort when empty
	got, stdin = (agy{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o"})
	if stdin {
		t.Errorf("agy does not take the prompt on stdin")
	}
	want = []string{
		"--output-format", "json",
		"--no-server",
		"--dangerously-skip-permissions",
		"-p=Your task is in the file p. Read it first and follow it exactly.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("write argv:\n got %q\nwant %q", got, want)
	}
	// agy has no turn or token limit flags, and baton's own time limit is used, so
	// --print-timeout is not passed either
	for _, bad := range []string{"--mode", "--add-dir", "--model", "--effort", "--max-turns", "--max-tokens", "--time-limit", "--print-timeout"} {
		if slices.Contains(got, bad) {
			t.Errorf("write argv has %s: %q", bad, got)
		}
	}
	// thinking "off" means no --effort flag (agy's --effort has no off value)
	got, _ = (agy{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o", Thinking: "off"})
	for _, a := range got {
		if a == "--effort" || strings.HasPrefix(a, "--effort=") {
			t.Errorf("thinking off passed --effort: %q", got)
		}
	}
}

func TestAgySandboxNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	out := t.TempDir()
	needs, err := (agy{}).Sandbox(Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	// the session bus: agy's sign-in is in the OS keyring
	if !needs.Bus {
		t.Error("agy needs the session bus (keyring sign-in)")
	}
	if len(needs.RW) != 0 {
		t.Errorf("rw: %v", needs.RW)
	}
	// the run's own bin dir, created under the export dir
	bin := filepath.Join(out, "agy-bin")
	if info, err := os.Stat(bin); err != nil || !info.IsDir() {
		t.Errorf("agy-bin not created: %v", err)
	}
	// the mount point created on the host when missing (bwrap needs it to exist)
	dst := filepath.Join(home, ".gemini", "antigravity-cli", "bin")
	if info, err := os.Stat(dst); err != nil || !info.IsDir() {
		t.Errorf("host mount point not created: %v", err)
	}
	// the run's agy-bin mounted read-write at the host's bin dir, nothing else
	want := []Mount{{Src: bin, Dst: dst, RW: true}}
	if !reflect.DeepEqual(needs.Mounts, want) {
		t.Errorf("mounts:\n got %+v\nwant %+v", needs.Mounts, want)
	}
	// the user's real bin dir is never the writable source: the user's own agy runs
	// what is in there later
	for _, m := range needs.Mounts {
		if m.RW && m.Src == dst {
			t.Errorf("the host bin dir mounted writable: %+v", m)
		}
	}
	// with the mount point already there the needs are the same
	needs, err = (agy{}).Sandbox(Run{OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !needs.Bus || len(needs.Mounts) != 1 || !needs.Mounts[0].RW || needs.Mounts[0].Dst != dst {
		t.Errorf("needs with existing mount point: %+v", needs)
	}
	if (agy{}).Name() != "agy" {
		t.Errorf("name: %q", (agy{}).Name())
	}
	if _, err := For("agy"); err != nil {
		t.Errorf("For(agy): %v", err)
	}
}

const agySuccessJSON = `{"conversation_id":"conv-1","status":"SUCCESS","response":"the report\nSTATUS: done","duration_seconds":2.1,"num_turns":1,"usage":{"input_tokens":12070,"output_tokens":36,"thinking_tokens":29,"cache_read_tokens":4,"total_tokens":12106}}`

func TestAgyOutcomeSuccess(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("I1220 19:51:08.123456 12345 cli.go:42] startup noise\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// success with a STATUS line: the report is the response field
	oc := (agy{}).ParseOutcome(0, agySuccessJSON, dir, stderr)
	if oc.Status != types.StatusDone || oc.Report != "the report\nSTATUS: done" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	if oc.Error != "" || oc.Transient {
		t.Errorf("error %q transient %v", oc.Error, oc.Transient)
	}
	// usage: the cache-read tokens sum into the input, the thinking tokens into the
	// output; without a finished_reason the stop reason is the lowercased status
	u := oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 12070+4 ||
		u.CachedInputTokens == nil || *u.CachedInputTokens != 4 ||
		u.OutputTokens == nil || *u.OutputTokens != 36+29 ||
		u.StopReason != "success" {
		t.Errorf("usage: %+v", u)
	}
	// success without a STATUS line is unknown
	out := `{"conversation_id":"conv-1","status":"SUCCESS","response":"just a report","usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":3,"cache_read_tokens":4}}`
	oc = (agy{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusUnknown {
		t.Errorf("status %q", oc.Status)
	}
	// a finished_reason wins over the lowercased status as the stop reason
	out = `{"conversation_id":"conv-1","status":"SUCCESS","response":"r\nSTATUS: done","finished_reason":"max_tokens","usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":3,"cache_read_tokens":4}}`
	oc = (agy{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Usage == nil || oc.Usage.StopReason != "max_tokens" {
		t.Errorf("status %q usage %+v", oc.Status, oc.Usage)
	}
	// no usage object: no usage
	out = `{"conversation_id":"conv-1","status":"SUCCESS","response":"r\nSTATUS: done"}`
	oc = (agy{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Usage != nil {
		t.Errorf("status %q usage %+v", oc.Status, oc.Usage)
	}
}

func TestAgyOutcomeFailed(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(stderr, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// glog log lines interleaved with the real error lines
	write("I1220 19:51:08.123456 12345 cli.go:42] starting up\n" +
		"W1220 19:51:09.123456 12345 cli.go:43] some warning\n" +
		"first real line\n" +
		"E1220 19:51:10.123456 12345 cli.go:44] an error log\n" +
		"second real line\n")
	// status ERROR: failed even at exit 0; the error is the error field plus the last
	// stderr lines that don't start with a glog prefix
	out := `{"conversation_id":"","status":"ERROR","response":"","error":"authentication failed or timed out","finished_reason":"error","usage":{"input_tokens":10,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":2}}`
	oc := (agy{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	if want := "authentication failed or timed out: first real line | second real line"; oc.Error != want {
		t.Errorf("error %q, want %q", oc.Error, want)
	}
	for _, noise := range []string{"I1220", "W1220", "E1220", "starting up", "some warning"} {
		if strings.Contains(oc.Error, noise) {
			t.Errorf("error %q keeps the glog noise %q", oc.Error, noise)
		}
	}
	// the usage of a failed run is still read; the stop reason is finished_reason
	u := oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 12 || u.StopReason != "error" {
		t.Errorf("usage: %+v", u)
	}
	// only the last 5 non-glog lines are kept
	write("l1\nI1220 19:51:08.123456 12345 cli.go:42] noise\nl2\nl3\nl4\nl5\nl6\nl7\n")
	out = `{"conversation_id":"","status":"ERROR","response":"","error":"boom","finished_reason":"error"}`
	oc = (agy{}).ParseOutcome(0, out, dir, stderr)
	if want := "boom: l3 | l4 | l5 | l6 | l7"; oc.Error != want {
		t.Errorf("error %q, want %q", oc.Error, want)
	}
	// stdout that isn't the JSON object: failed, the error is the stderr tail alone
	oc = (agy{}).ParseOutcome(0, "not json\n", dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	if want := "l3 | l4 | l5 | l6 | l7"; oc.Error != want {
		t.Errorf("error %q, want %q", oc.Error, want)
	}
	if oc.Transient {
		t.Errorf("transient without a failure message")
	}
	// a non-zero exit code fails the run even when the JSON says SUCCESS
	oc = (agy{}).ParseOutcome(1, agySuccessJSON, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	if want := "l3 | l4 | l5 | l6 | l7"; oc.Error != want {
		t.Errorf("error %q, want %q", oc.Error, want)
	}
	// all-glog stderr leaves no tail
	write("I1220 19:51:08.123456 12345 cli.go:42] noise\nE1220 19:51:09.123456 12345 cli.go:43] noise\n")
	oc = (agy{}).ParseOutcome(0, out, dir, stderr)
	if oc.Error != "boom" {
		t.Errorf("error %q, want %q", oc.Error, "boom")
	}
}

func TestAgyTransient(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the same rule as codex: an overloaded server is transient, quota is not
	for _, tc := range []struct {
		msg  string
		want bool
	}{
		{"HTTP 503: backend overloaded", true},
		{"HTTP 500: internal error", true},
		{"HTTP 529: overloaded", true},
		{"429 too many requests", false},
		{"rate limit exceeded", false},
		{"quota exceeded", false},
		{"authentication failed or timed out", false},
	} {
		out := `{"conversation_id":"","status":"ERROR","response":"","error":` + strconv.Quote(tc.msg) + `,"finished_reason":"error"}`
		oc := (agy{}).ParseOutcome(1, out, dir, stderr)
		if oc.Status != types.StatusFailed {
			t.Errorf("%q: status %q", tc.msg, oc.Status)
		}
		if oc.Transient != tc.want {
			t.Errorf("%q: transient %v, want %v", tc.msg, oc.Transient, tc.want)
		}
	}
}

// TestAgyLead is milestone 5: agy has no system-prompt option, so the lead's argv is an
// initial prompt (-i=, the = form) pointing at the guide file.
func TestAgyLead(t *testing.T) {
	argv, env, err := (agy{}).Lead(LeadRun{
		GuideFile: "/d/guide.md", GuideText: "GUIDE", Dir: "/d",
		Model: "m", Thinking: "high", Args: []string{"--extra"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-i=Read the file /d/guide.md now: it explains your role in this session. Then reply with one line saying you are ready, and wait for my first request.",
		"--model", "m", "--effort", "high", "--extra",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv:\n got %q\nwant %q", argv, want)
	}
	if len(env) != 0 {
		t.Errorf("env: %v", env)
	}
	// thinking "off" means no --effort flag, as in Argv
	argv, _, err = (agy{}).Lead(LeadRun{GuideFile: "/d/guide.md", Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 1 || !strings.HasPrefix(argv[0], "-i=Read the file /d/guide.md now:") {
		t.Errorf("off argv: %q", argv)
	}
}
