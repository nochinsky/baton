package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/nochinsky/baton/internal/config"
)

// execCall captures one execLead call.
type execCall struct {
	path string
	argv []string
	env  []string
}

// captureExecLead replaces execLead with a capture and returns it.
func captureExecLead(t *testing.T) *execCall {
	t.Helper()
	call := &execCall{}
	old := execLead
	execLead = func(argv0 string, argv []string, envv []string) error {
		call.path = argv0
		call.argv = argv
		call.env = envv
		return nil
	}
	t.Cleanup(func() { execLead = old })
	return call
}

// setupLead points the state, config and home dirs at temp dirs, writes the given
// config text, and puts a fake executable named after each cli on PATH (the workers
// have no command key: their CLI is looked up on PATH, as for a real user).
func setupLead(t *testing.T, configText string, clis ...string) (stateDir, bin string) {
	t.Helper()
	stateDir = t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	cfgDir := filepath.Join(configHome, "baton")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(configText), 0o644); err != nil {
		t.Fatal(err)
	}
	bin = t.TempDir()
	for _, name := range clis {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return stateDir, bin
}

// envValue returns the value of the last key= entry in env, and whether it was there.
func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return env[i][len(prefix):], true
		}
	}
	return "", false
}

// TestBatonStartsLead is milestone 5: `baton` with no arguments starts the first
// worker's CLI as the lead, replacing the baton process (execLead) with the CLI's path,
// argv and environment; the guide and the adapter's files are written first.
func TestBatonStartsLead(t *testing.T) {
	state, bin := setupLead(t, `
[[worker]]
name = "mistral"
cli = "vibe"
model = "m1"
thinking = "max"
args = ["--extra"]

[[worker]]
name = "claude"
cli = "claude"
`, "vibe", "claude")
	call := captureExecLead(t)
	_, stderr, code := runMain(t)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	// the first worker's CLI, found on PATH
	wantPath := filepath.Join(bin, "vibe")
	if call.path != wantPath {
		t.Errorf("path %q, want %q", call.path, wantPath)
	}
	// argv: the command name as a shell passes it, then the adapter's lead argv with
	// the worker's model, thinking and args
	wantArgv := []string{"vibe", "--agent", "baton-lead", "--model", "m1", "--thinking", "max", "--extra"}
	if !reflect.DeepEqual(call.argv, wantArgv) {
		t.Errorf("argv:\n got %q\nwant %q", call.argv, wantArgv)
	}
	// env: the adapter's VIBE_AGENT_PATHS added to the process environment
	dir := filepath.Join(state, "baton", "lead", strconv.Itoa(os.Getpid()))
	pathsJSON, ok := envValue(call.env, "VIBE_AGENT_PATHS")
	if !ok {
		t.Fatalf("env lacks VIBE_AGENT_PATHS (%d entries)", len(call.env))
	}
	var paths []string
	if err := json.Unmarshal([]byte(pathsJSON), &paths); err != nil {
		t.Fatalf("VIBE_AGENT_PATHS is not JSON: %v", err)
	}
	if !reflect.DeepEqual(paths, []string{filepath.Join(dir, "agents")}) {
		t.Errorf("VIBE_AGENT_PATHS: %v", paths)
	}
	// the guide was written with the workers table, and vibe's profile with it
	guideFile := filepath.Join(dir, "guide.md")
	data, err := os.ReadFile(guideFile)
	if err != nil {
		t.Fatalf("guide.md: %v", err)
	}
	for _, want := range []string{"# baton: you are the lead", "## Your workers right now", "mistral", "claude", "m1",
		"You are `mistral` in this table (vibe, tier cheap)"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("guide.md lacks %q", want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "baton-lead.toml")); err != nil {
		t.Errorf("vibe profile: %v", err)
	}
}

// TestLeadAsPicksWorker is milestone 5: `baton lead --as NAME` starts that worker
// instead of the default.
func TestLeadAsPicksWorker(t *testing.T) {
	_, bin := setupLead(t, `
[[worker]]
name = "mistral"
cli = "vibe"

[[worker]]
name = "claude"
cli = "claude"
model = "sonnet"
`, "vibe", "claude")
	call := captureExecLead(t)
	_, stderr, code := runMain(t, "lead", "--as", "claude")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if call.path != filepath.Join(bin, "claude") {
		t.Errorf("path %q", call.path)
	}
	if len(call.argv) < 3 || call.argv[0] != "claude" || call.argv[1] != "--append-system-prompt" {
		t.Errorf("argv: %q", call.argv)
	} else if !strings.Contains(call.argv[2], "# baton: you are the lead") {
		t.Errorf("the guide is not in --append-system-prompt: %.100s", call.argv[2])
	}
	if !slices.Contains(call.argv, "sonnet") {
		t.Errorf("the worker's model is not in the argv: %q", call.argv)
	}
	// plain `baton --as NAME` (and --as=NAME) is the same as `baton lead --as NAME`
	for _, args := range [][]string{{"--as", "claude"}, {"--as=claude"}} {
		call := captureExecLead(t)
		if _, stderr, code := runMain(t, args...); code != 0 {
			t.Fatalf("%q: code %d, stderr %s", args, code, stderr)
		}
		if call.path != filepath.Join(bin, "claude") {
			t.Errorf("%q: path %q", args, call.path)
		}
	}
	// extra positional arguments are a usage error
	_, _, code = runMain(t, "lead", "extra")
	if code != 2 {
		t.Errorf("lead with a positional arg: code %d", code)
	}
}

// TestLeadUnknownWorker is milestone 5: an unknown --as name fails before anything is
// exec'd.
func TestLeadUnknownWorker(t *testing.T) {
	setupLead(t, "[[worker]]\nname = \"mistral\"\ncli = \"vibe\"\n", "vibe")
	call := captureExecLead(t)
	_, stderr, code := runMain(t, "lead", "--as", "nope")
	if code != 1 || !strings.Contains(stderr, `unknown worker "nope"`) {
		t.Errorf("code %d, stderr %s", code, stderr)
	}
	if call.path != "" {
		t.Errorf("execLead called with %q", call.path)
	}
}

// TestLeadConfigLead is milestone 5: the config's top-level lead key picks the default
// worker `baton` starts.
func TestLeadConfigLead(t *testing.T) {
	_, bin := setupLead(t, `
lead = "claude"

[[worker]]
name = "mistral"
cli = "vibe"

[[worker]]
name = "claude"
cli = "claude"
`, "vibe", "claude")
	call := captureExecLead(t)
	_, stderr, code := runMain(t)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if call.path != filepath.Join(bin, "claude") {
		t.Errorf("path %q, want the config lead's CLI", call.path)
	}
	// --as overrides the config's lead for this session
	call2 := captureExecLead(t)
	_, stderr, code = runMain(t, "lead", "--as", "mistral")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if call2.path != filepath.Join(bin, "vibe") {
		t.Errorf("path %q, want --as to override the config lead", call2.path)
	}
}

// TestLeadCLINotOnPATH is milestone 5: a worker whose CLI is not on PATH fails with a
// clear error instead of exec'ing anything.
func TestLeadCLINotOnPATH(t *testing.T) {
	setupLead(t, "[[worker]]\nname = \"mistral\"\ncli = \"vibe\"\n")
	call := captureExecLead(t)
	_, stderr, code := runMain(t)
	if code != 1 || !strings.Contains(stderr, "not found on PATH") {
		t.Errorf("code %d, stderr %s", code, stderr)
	}
	if call.path != "" {
		t.Errorf("execLead called with %q", call.path)
	}
}

// TestLeadDirRemovesDeadPids is milestone 5: a fresh lead directory is made per pid,
// and the directories of leads whose pid is no longer running are removed.
func TestLeadDirRemovesDeadPids(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	deadPid := 999999999 // above this machine's pid_max, so it cannot be running
	if err := syscall.Kill(deadPid, 0); err == nil {
		t.Skip("pid unexpectedly running")
	}
	state, err := config.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(state, "lead")
	dead := filepath.Join(root, strconv.Itoa(deadPid))
	alive := filepath.Join(root, strconv.Itoa(os.Getpid()))
	weird := filepath.Join(root, "not-a-pid")
	for _, d := range []string{dead, alive, weird} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := leadDir()
	if err != nil {
		t.Fatal(err)
	}
	if dir != alive {
		t.Errorf("dir %q, want %q", dir, alive)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("the dead lead's directory was not removed")
	}
	if _, err := os.Stat(alive); err != nil {
		t.Errorf("this pid's directory was removed: %v", err)
	}
	if _, err := os.Stat(weird); err != nil {
		t.Errorf("a non-pid entry was removed: %v", err)
	}
}

// TestGuideCommand is milestone 5: `baton guide` prints the guide and the workers
// table, for a lead started by hand.
func TestGuideCommand(t *testing.T) {
	setupLead(t, `
[[worker]]
name = "mistral"
cli = "vibe"
model = "m1"
args = ["--extra"]
`, "vibe")
	stdout, _, code := runMain(t, "guide")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	for _, want := range []string{"# baton: you are the lead", "## Your workers right now", "mistral", "vibe", "m1", "--extra"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%.400s", want, stdout)
		}
	}
	// the workers table is in a code block at the end
	if !strings.Contains(stdout, "```\nmistral") {
		t.Errorf("the workers table is not in a code block:\n%.400s", stdout)
	}
	// the lead's guide points at the setup guide
	if !strings.Contains(stdout, "baton guide setup") {
		t.Error("the guide does not mention `baton guide setup`")
	}
	_, _, code = runMain(t, "guide", "extra")
	if code != 2 {
		t.Errorf("guide with an argument: code %d", code)
	}
	// `baton guide setup` prints the setup guide, with both example setups
	stdout, _, code = runMain(t, "guide", "setup")
	if code != 0 {
		t.Fatalf("guide setup: code %d", code)
	}
	for _, want := range []string{"# baton: setting it up", "Subscription stacker", "Local-first", "## Local models"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("guide setup lacks %q", want)
		}
	}
}

// TestHelpCommand is milestone 5: `baton help`, -h and --help print the usage (no
// arguments starts the lead instead).
func TestHelpCommand(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		stdout, _, code := runMain(t, args...)
		if code != 0 {
			t.Errorf("%v: code %d", args, code)
		}
		for _, want := range []string{"usage: baton", "lead", "guide", "setup", "explore", "workers", "doctor"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("%v: usage lacks %q", args, want)
			}
		}
	}
}

// TestMergeEnv is milestone 5: the adapter's environment is added to the process's,
// replacing an existing value for the same key rather than duplicating it.
func TestMergeEnv(t *testing.T) {
	t.Setenv("BATON_MERGE_TEST", "old")
	env := mergeEnv(map[string]string{"BATON_MERGE_TEST": "new", "BATON_MERGE_ADDED": "x"})
	count := 0
	for _, e := range env {
		if strings.HasPrefix(e, "BATON_MERGE_TEST=") {
			count++
			if e != "BATON_MERGE_TEST=new" {
				t.Errorf("entry %q", e)
			}
		}
	}
	if count != 1 {
		t.Errorf("BATON_MERGE_TEST appears %d times", count)
	}
	if !slices.Contains(env, "BATON_MERGE_ADDED=x") {
		t.Errorf("the added variable is missing")
	}
	if !reflect.DeepEqual(mergeEnv(nil), os.Environ()) {
		t.Errorf("mergeEnv(nil) changed the environment")
	}
}

// TestLeadExecError is milestone 5: when the exec itself fails, the command reports it.
func TestLeadExecError(t *testing.T) {
	setupLead(t, "[[worker]]\nname = \"mistral\"\ncli = \"vibe\"\n", "vibe")
	old := execLead
	execLead = func(argv0 string, argv []string, envv []string) error {
		return syscall.ENOENT
	}
	t.Cleanup(func() { execLead = old })
	_, stderr, code := runMain(t)
	if code != 1 || !strings.Contains(stderr, "could not start") {
		t.Errorf("code %d, stderr %s", code, stderr)
	}
}

// TestLeadPassThroughArgs: everything after `--` is appended to the lead CLI's argv,
// after the adapter's own arguments, unchanged; without `--` a positional argument is
// still a usage error.
func TestLeadPassThroughArgs(t *testing.T) {
	_, bin := setupLead(t, `
[[worker]]
name = "mistral"
cli = "vibe"

[[worker]]
name = "claude"
cli = "claude"
`, "vibe", "claude")
	// baton -- --resume x: plain baton with `--` starts the lead with the args
	call := captureExecLead(t)
	_, stderr, code := runMain(t, "--", "--resume", "x")
	if code != 0 {
		t.Fatalf("baton -- --resume x: code %d, stderr %s", code, stderr)
	}
	if call.path != filepath.Join(bin, "vibe") {
		t.Errorf("path %q, want the default lead's CLI", call.path)
	}
	// the adapter's own arguments first (vibe's --agent baton-lead), the pass-through last
	if len(call.argv) < 4 || call.argv[0] != "vibe" || call.argv[1] != "--agent" || call.argv[2] != "baton-lead" {
		t.Errorf("argv: %q", call.argv)
	}
	if got := call.argv[len(call.argv)-2:]; !reflect.DeepEqual(got, []string{"--resume", "x"}) {
		t.Errorf("the pass-through args are not last, unchanged: %q", call.argv)
	}
	// baton --as W -- -c: the --as rewrite lets `--` through
	call2 := captureExecLead(t)
	_, stderr, code = runMain(t, "--as", "claude", "--", "-c")
	if code != 0 {
		t.Fatalf("baton --as claude -- -c: code %d, stderr %s", code, stderr)
	}
	if call2.path != filepath.Join(bin, "claude") {
		t.Errorf("path %q, want --as's CLI", call2.path)
	}
	if got := call2.argv[len(call2.argv)-1:]; !reflect.DeepEqual(got, []string{"-c"}) {
		t.Errorf("the pass-through arg is not last: %q", call2.argv)
	}
	// baton lead --as W -- -c is the same
	call3 := captureExecLead(t)
	_, stderr, code = runMain(t, "lead", "--as", "claude", "--", "-c")
	if code != 0 {
		t.Fatalf("baton lead --as claude -- -c: code %d, stderr %s", code, stderr)
	}
	if call3.path != filepath.Join(bin, "claude") || call3.argv[len(call3.argv)-1] != "-c" {
		t.Errorf("path %q argv %q", call3.path, call3.argv)
	}
	// without `--`, a positional argument is still an error
	if _, _, code := runMain(t, "lead", "extra"); code != 2 {
		t.Errorf("lead extra: code %d, want 2", code)
	}
	// and so is a positional before the `--`
	if _, _, code := runMain(t, "lead", "extra", "--", "-c"); code != 2 {
		t.Errorf("lead extra -- -c: code %d, want 2", code)
	}
}
