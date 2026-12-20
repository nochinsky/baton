package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/adapter"
)

// setupChallenge points the state, config and home dirs at temp dirs, configures three
// workers — mistral (vibe) as the lead, then local (vibe) and claude (claude) — all
// played by the test binary (each worker's command is a symlink named after its CLI, so
// TestMain tells them apart), and replaces the sandbox with a pass-through. It returns
// the state dir.
func setupChallenge(t *testing.T) (stateDir string) {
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
	toml := fmt.Sprintf("lead = \"mistral\"\n\n[[worker]]\nname = \"mistral\"\ncli = \"vibe\"\ncommand = %q\nparallel = 2\n\n[[worker]]\nname = \"local\"\ncli = \"vibe\"\ncommand = %q\nparallel = 2\n\n[[worker]]\nname = \"claude\"\ncli = \"claude\"\ncommand = %q\nparallel = 2\n",
		fakeCLICommand(t, "vibe"), fakeCLICommand(t, "vibe"), fakeCLICommand(t, "claude"))
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		env := os.Environ()
		for k, v := range needs.Env {
			env = append(env, k+"="+v)
		}
		return argv, env, func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old })
	return stateDir
}

// challengePlan writes a plan file and returns its path.
func challengePlan(t *testing.T) string {
	t.Helper()
	plan := filepath.Join(t.TempDir(), "PLAN.md")
	writeFile(t, plan, "# Rewrite the parser\nMove to a hand-written lexer.\n")
	return plan
}

func TestChallengeEndToEnd(t *testing.T) {
	state := setupChallenge(t)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	dir := t.TempDir()
	plan := challengePlan(t)
	stdout, stderr, code := runMain(t, "challenge", "--task", plan, "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	// The default critic is the first worker whose cli differs from the lead's:
	// claude, not local — local shares the lead mistral's vibe cli.
	for _, want := range []string{`"status": "done"`, `"mode": "explore"`, `"worker": "claude"`, "--- claude's report ---"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["mode"] != "explore" || res["worker"] != "claude" || res["title"] != "challenge: Rewrite the parser" {
		t.Errorf("result: %v", res)
	}
	// The prompt is the challenge preamble with {dir} replaced, then the plan text.
	prompt, err := os.ReadFile(filepath.Join(logDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	prefix := strings.ReplaceAll(challengePreamble, "{dir}", resolvedDir)
	if !strings.HasPrefix(string(prompt), prefix) {
		t.Errorf("prompt does not start with the challenge preamble (dir %s):\n%s", resolvedDir, prompt)
	}
	if !strings.Contains(string(prompt), "# Rewrite the parser\nMove to a hand-written lexer.\n") {
		t.Errorf("prompt lacks the plan text:\n%s", prompt)
	}
	// The fake's report has no VERDICT line: no verdict is printed.
	if strings.Contains(stdout, "--- verdict:") {
		t.Errorf("a verdict was printed though the report has none:\n%s", stdout)
	}
}

func TestChallengeToFlag(t *testing.T) {
	state := setupChallenge(t)
	dir := t.TempDir()
	plan := challengePlan(t)
	// --to overrides the different-cli default, even for a worker with the lead's cli.
	stdout, stderr, code := runMain(t, "challenge", "--task", plan, "--dir", dir, "--to", "local")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"worker": "local"`) {
		t.Errorf("stdout lacks the --to worker:\n%s", stdout)
	}
	if res := loadResult(t, state, runID(t, state)); res["worker"] != "local" {
		t.Errorf("result: %v", res)
	}
}

func TestParseChallengeVerdict(t *testing.T) {
	for _, c := range []struct {
		report string
		want   string
	}{
		{"looks sound\nVERDICT: proceed", "proceed"},
		{"VERDICT: proceed with changes", "proceed with changes"},
		{"VERDICT: rethink", "rethink"},
		{"VERDICT: PROCEED", "proceed"},
		{"VERDICT: Proceed With Changes", "proceed with changes"},
		{"**VERDICT: proceed**", "proceed"},
		{"**VERDICT: proceed with changes**", "proceed with changes"},
		{"VERDICT: proceed.", "proceed"},
		{"VERDICT: proceed with changes.", "proceed with changes"},
		// whole-word: proceed with changes is not proceed, and a longer word is nothing
		{"VERDICT: proceed with changes to the lexer", ""},
		{"VERDICT: proceeding", ""},
		{"VERDICT: rethinkable", ""},
		{"VERDICT: rethink\n\non reflection, fine\nVERDICT: proceed", "proceed"}, // the last one wins
		{"no verdict line", ""},
		{"STATUS: done", ""},
		{"", ""},
	} {
		if got := parseChallengeVerdict(c.report); got != c.want {
			t.Errorf("parseChallengeVerdict(%q) = %q, want %q", c.report, got, c.want)
		}
	}
}

func TestChallengePrintsVerdict(t *testing.T) {
	state := setupChallenge(t)
	// the claude fake's report ends in this VERDICT line (and has no STATUS line)
	t.Setenv("BATON_FAKE_VERDICT", "proceed with changes")
	dir := t.TempDir()
	plan := challengePlan(t)
	stdout, stderr, code := runMain(t, "challenge", "--task", plan, "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, "--- verdict: proceed with changes ---") {
		t.Errorf("stdout lacks the verdict line:\n%s", stdout)
	}
	// the verdict prints after the report
	if strings.Index(stdout, "--- verdict:") < strings.Index(stdout, "--- claude's report ---") {
		t.Errorf("the verdict line is not after the report:\n%s", stdout)
	}
	// text only: the record gains no verdict field
	res := loadResult(t, state, runID(t, state))
	if _, ok := res["verdict"]; ok {
		t.Errorf("the record gained a verdict field: %v", res)
	}
	if res["mode"] != "explore" || res["worker"] != "claude" {
		t.Errorf("result: %v", res)
	}
}

func TestChallengeUsageErrors(t *testing.T) {
	setupChallenge(t)
	// --task missing is a usage error
	_, stderr, code := runMain(t, "challenge")
	if code != 2 || !strings.Contains(stderr, "challenge needs --task") {
		t.Errorf("challenge without --task: code %d, stderr %s", code, stderr)
	}
}
