package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

func TestOpencodeArgv(t *testing.T) {
	// read-only, with model, thinking, add-dirs and the worker's args
	got, stdin := (opencode{}).Argv(Run{
		PromptFile: "/p/prompt-1.md", Workdir: "/w", ReadOnly: true,
		MaxTurns: 60, MaxTokens: 1500000, TimeLimit: 540,
		OutputDir: "/p/export-1", AddDirs: []string{"/extra"},
		Model: "anthropic/claude-sonnet-4", Thinking: "high", Args: []string{"--title", "baton"},
	})
	if !stdin {
		t.Errorf("opencode takes the prompt on stdin")
	}
	want := []string{
		"run",
		"--standalone",
		"--format", "json",
		"--auto",
		"--agent", "plan", // read-only: opencode's built-in read-only agent
		"-m", "anthropic/claude-sonnet-4",
		"--title", "baton", // the worker's args, last
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n got %q\nwant %q", got, want)
	}
	// write mode: no --agent plan, no -m when the model is empty
	got, stdin = (opencode{}).Argv(Run{PromptFile: "p", Workdir: "w", MaxTurns: 1, MaxTokens: 2, TimeLimit: 3, OutputDir: "o"})
	if !stdin {
		t.Errorf("opencode takes the prompt on stdin")
	}
	want = []string{"run", "--standalone", "--format", "json", "--auto"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("write argv:\n got %q\nwant %q", got, want)
	}
	// no turn, token or time limit flags exist, thinking is ignored (variants live in
	// the model name), and add-dirs need no flag: bubblewrap leaves them readable
	for _, bad := range []string{"--agent", "-m", "--max-turns", "--max-tokens", "--time-limit", "--add-dir", "--thinking", "--prompt-file"} {
		if slices.Contains(got, bad) {
			t.Errorf("write argv has %s: %q", bad, got)
		}
	}
	// thinking never reaches the argv, whatever its value
	got, _ = (opencode{}).Argv(Run{PromptFile: "p", Workdir: "w", OutputDir: "o", Thinking: "max", AddDirs: []string{"/extra"}})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv with thinking and add-dirs:\n got %q\nwant %q", got, want)
	}
}

// TestOpencodeSandboxXDG: with the XDG base directories set, the data dir, the state
// dir opencode creates at start, and the user's cache are taken from them; the state dir
// is created on the host, since opencode exits when it cannot create it in the sandbox.
func TestOpencodeSandboxXDG(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	data, state, cache := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CACHE_HOME", cache)
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	if err := os.MkdirAll(filepath.Join(cache, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	needs, err := (opencode{}).Sandbox(Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(needs.RW, []string{filepath.Join(data, "opencode")}) {
		t.Errorf("rw: %v", needs.RW)
	}
	if got := needs.Env["XDG_STATE_HOME"]; got != filepath.Join(out, "state") {
		t.Errorf("XDG_STATE_HOME %q is not the run's own", got)
	}
	if info, err := os.Stat(filepath.Join(cfgHome, "opencode")); err != nil || !info.IsDir() {
		t.Errorf("config dir not created: %v", err)
	}
	want := []Mount{{Src: filepath.Join(cache, "opencode"), Dst: filepath.Join(out, "cache", "opencode")}}
	if !reflect.DeepEqual(needs.Mounts, want) {
		t.Errorf("mounts:\n got %+v\nwant %+v", needs.Mounts, want)
	}
}

func TestOpencodeSandboxNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	out := t.TempDir()
	needs, err := (opencode{}).Sandbox(Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	// the data dir is created when missing and bound writable at the same path
	dataDir := filepath.Join(home, ".local", "share", "opencode")
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Errorf("data dir not created: %v", err)
	}
	if !reflect.DeepEqual(needs.RW, []string{dataDir}) {
		t.Errorf("rw: %v", needs.RW)
	}
	// the state dir is the run's own: the user's holds their background service's password
	if got := needs.Env["XDG_STATE_HOME"]; got != filepath.Join(out, "state") {
		t.Errorf("XDG_STATE_HOME %q is not the run's own", got)
	}
	if info, err := os.Stat(filepath.Join(out, "state")); err != nil || !info.IsDir() {
		t.Errorf("state dir not created: %v", err)
	}
	// the cache lives under the run's output dir, not in the user's real cache
	cacheDir := filepath.Join(out, "cache")
	if needs.Env["XDG_CACHE_HOME"] != cacheDir {
		t.Errorf("XDG_CACHE_HOME: %v", needs.Env)
	}
	if info, err := os.Stat(cacheDir); err != nil || !info.IsDir() {
		t.Errorf("cache dir not created: %v", err)
	}
	if len(needs.Mounts) != 0 {
		t.Errorf("mounts without ~/.cache/opencode: %+v", needs.Mounts)
	}
	if needs.Bus {
		t.Error("opencode must not get the session bus")
	}
	// with a user cache it mounts read-only at the private cache path, so the run reads
	// it but cannot plant code in it
	userCache := filepath.Join(home, ".cache", "opencode")
	if err := os.MkdirAll(userCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userCache, "pkg.json"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	needs, err = (opencode{}).Sandbox(Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	want := []Mount{{Src: userCache, Dst: filepath.Join(cacheDir, "opencode")}}
	if !reflect.DeepEqual(needs.Mounts, want) {
		t.Errorf("mounts:\n got %+v\nwant %+v", needs.Mounts, want)
	}
	// the user's real cache is nowhere writable
	for _, m := range needs.Mounts {
		if m.RW {
			t.Errorf("writable mount: %+v", m)
		}
	}
	for _, p := range needs.RW {
		if p == userCache || strings.HasPrefix(p, filepath.Join(home, ".cache")) {
			t.Errorf("user cache writable: %v", needs.RW)
		}
	}
	if (opencode{}).Name() != "opencode" {
		t.Errorf("name: %q", (opencode{}).Name())
	}
	if _, err := For("opencode"); err != nil {
		t.Errorf("For(opencode): %v", err)
	}
}

// opencodeLines joins JSON event lines into an opencode stdout.
func opencodeLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

const opencodeStepA = `{"type":"step_finish","part":{"messageID":"msg_A","type":"step-finish","reason":"tool-calls","cost":0.25,"tokens":{"input":9818,"output":32,"reasoning":0,"cache":{"read":100,"write":0}}}}`
const opencodeStepB = `{"type":"step_finish","part":{"messageID":"msg_B","type":"step-finish","reason":"stop","cost":0.5,"tokens":{"input":500,"output":10,"reasoning":5,"cache":{"read":50,"write":0}}}}`

func TestOpencodeOutcomeSuccess(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("warmup line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// success with a STATUS line: the report is the text parts of the last message that
	// has any (msg_A only ran a tool), and the usage sums over both step_finish events
	out := opencodeLines(
		`{"type":"step_start","part":{"messageID":"msg_A","type":"step-start"}}`,
		`{"type":"tool_use","part":{"messageID":"msg_A","type":"tool","tool":"bash","state":{"status":"completed"}}}`,
		opencodeStepA,
		`{"type":"step_start","part":{"messageID":"msg_B","type":"step-start"}}`,
		`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"the report\nSTATUS: done"}}`,
		opencodeStepB,
	)
	oc := (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone || oc.Report != "the report\nSTATUS: done" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	if oc.Error != "" || oc.Transient {
		t.Errorf("error %q transient %v", oc.Error, oc.Transient)
	}
	// usage: input includes the cache reads, output includes the reasoning tokens, cost
	// sums, and the stop reason is the last step_finish's
	u := oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 9818+100+500+50 ||
		u.CachedInputTokens == nil || *u.CachedInputTokens != 100+50 ||
		u.OutputTokens == nil || *u.OutputTokens != 32+0+10+5 ||
		u.CostUSD == nil || *u.CostUSD != 0.25+0.5 ||
		u.StopReason != "stop" {
		t.Errorf("usage: %+v", u)
	}
	// success without a STATUS line is unknown
	out = opencodeLines(
		`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"just a report"}}`,
		opencodeStepB,
	)
	oc = (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusUnknown {
		t.Errorf("status %q", oc.Status)
	}
	// a message's text parts join with blank lines in first-arrival order, a part sent
	// again replaces its text, and the last message with any text wins: msg_A's earlier
	// text and msg_C's later tool-only step do not displace msg_B's report
	out = opencodeLines(
		`{"type":"text","part":{"id":"prt_1","messageID":"msg_A","type":"text","text":"first"}}`,
		opencodeStepA,
		`{"type":"text","part":{"id":"prt_2","messageID":"msg_B","type":"text","text":"the draft"}}`,
		`{"type":"text","part":{"id":"prt_3","messageID":"msg_B","type":"text","text":"STATUS: partial"}}`,
		`{"type":"text","part":{"id":"prt_2","messageID":"msg_B","type":"text","text":"the report"}}`,
		opencodeStepB,
		`{"type":"step_start","part":{"messageID":"msg_C","type":"step-start"}}`,
		`{"type":"step_finish","part":{"messageID":"msg_C","type":"step-finish","reason":"tool-calls","cost":0.125,"tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}}`,
	)
	oc = (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusPartial || oc.Report != "the report\n\nSTATUS: partial" {
		t.Errorf("status %q report %q", oc.Status, oc.Report)
	}
	// the usage still sums over all three steps, and the stop reason is the last one's
	u = oc.Usage
	if u == nil || u.InputTokens == nil || *u.InputTokens != 9818+100+500+50+1 ||
		u.CostUSD == nil || *u.CostUSD != 0.25+0.5+0.125 ||
		u.StopReason != "tool-calls" {
		t.Errorf("usage: %+v", u)
	}
}

func TestOpencodeOutcomeFailed(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(stderr, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("l1\nl2\nl3\nl4\nl5\nl6\n")
	// an error event fails the run; the message is its error field's message string, plus
	// the last 5 stderr lines as for codex
	out := opencodeLines(
		`{"type":"step_start","part":{"messageID":"msg_A","type":"step-start"}}`,
		`{"type":"error","error":{"message":"stream disconnected"}}`,
	)
	oc := (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed || oc.Transient {
		t.Errorf("status %q transient %v", oc.Status, oc.Transient)
	}
	for _, want := range []string{"stream disconnected", "l2 | l3 | l4 | l5 | l6"} {
		if !strings.Contains(oc.Error, want) {
			t.Errorf("error %q lacks %q", oc.Error, want)
		}
	}
	// the message can sit in error.data.message
	out = opencodeLines(`{"type":"error","error":{"name":"APIError","data":{"message":"provider exploded"}}}`)
	oc = (opencode{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed || !strings.Contains(oc.Error, "provider exploded") {
		t.Errorf("status %q error %q", oc.Status, oc.Error)
	}
	// a plain string error is its own message
	out = opencodeLines(`{"type":"error","error":"boom"}`)
	oc = (opencode{}).ParseOutcome(1, out, dir, stderr)
	if !strings.Contains(oc.Error, "boom") {
		t.Errorf("error %q", oc.Error)
	}
	// any other shape renders as compact JSON
	out = opencodeLines(`{"type":"error","error":{"code": 500, "name": "APIError"}}`)
	oc = (opencode{}).ParseOutcome(1, out, dir, stderr)
	if !strings.Contains(oc.Error, `{"code":500,"name":"APIError"}`) {
		t.Errorf("error %q", oc.Error)
	}
	// no step_finish at all: failed even at exit 0 with a report
	out = opencodeLines(
		`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"r\nSTATUS: done"}}`,
	)
	oc = (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	if oc.Usage != nil {
		t.Errorf("usage without a step_finish: %+v", oc.Usage)
	}
	// a non-zero exit code fails the run even when the events say success
	out = opencodeLines(
		`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"r\nSTATUS: done"}}`,
		opencodeStepB,
	)
	oc = (opencode{}).ParseOutcome(1, out, dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
	// not JSON lines at all: no step_finish, so failed; lenient, no crash
	oc = (opencode{}).ParseOutcome(0, "not json\n", dir, stderr)
	if oc.Status != types.StatusFailed {
		t.Errorf("status %q", oc.Status)
	}
}

func TestOpencodeTransient(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the same rule as codex: an overloaded server is transient, 429/rate limit/quota not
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
		out := opencodeLines(`{"type":"error","error":{"message":` + strconv.Quote(tc.msg) + `}}`)
		oc := (opencode{}).ParseOutcome(1, out, dir, stderr)
		if oc.Status != types.StatusFailed {
			t.Errorf("%q: status %q", tc.msg, oc.Status)
		}
		if oc.Transient != tc.want {
			t.Errorf("%q: transient %v, want %v", tc.msg, oc.Transient, tc.want)
		}
	}
}

// TestOpencodeLead is milestone 5: the lead's opencode takes no argv instructions; the
// guide file goes in OPENCODE_CONFIG_CONTENT's instructions, JSON-encoded.
func TestOpencodeLead(t *testing.T) {
	argv, env, err := (opencode{}).Lead(LeadRun{
		GuideFile: "/d/guide.md", GuideText: "GUIDE", Dir: "/d",
		Model: "provider/model", Args: []string{"--extra"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-m", "provider/model", "--extra"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv:\n got %q\nwant %q", argv, want)
	}
	if len(env) != 1 {
		t.Errorf("env: %v", env)
	}
	var content struct {
		Instructions []string `json:"instructions"`
	}
	if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &content); err != nil {
		t.Fatalf("OPENCODE_CONFIG_CONTENT is not JSON: %v", err)
	}
	if !reflect.DeepEqual(content.Instructions, []string{"/d/guide.md"}) {
		t.Errorf("instructions: %v", content.Instructions)
	}
	// no model: no -m flag, and thinking is ignored as in Argv
	argv, _, err = (opencode{}).Lead(LeadRun{GuideFile: "/d/guide.md", Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 0 {
		t.Errorf("argv: %q", argv)
	}
}
