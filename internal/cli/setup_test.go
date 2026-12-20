package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nochinsky/baton/internal/config"
)

// setupSetup points the state, config and home dirs at temp dirs and puts a fake
// executable named after each given CLI on PATH (setup only looks them up). It pins
// stdinIsTerminal to false: under `go test` stdin is the null device, which the
// character-device check reads as a terminal, and these tests exercise the
// non-interactive path.
func setupSetup(t *testing.T, clis ...string) (configHome string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configHome = t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	for _, name := range clis {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	oldTerm := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = oldTerm })
	return configHome
}

// setupConfigPath is where setup writes and config.Load reads, for the test's config home.
func setupConfigPath(configHome string) string {
	return filepath.Join(configHome, "baton", "config.toml")
}

func TestSetupLeadName(t *testing.T) {
	for _, c := range []struct {
		clis []string
		want string
	}{
		{[]string{"agy", "codex", "vibe"}, "codex"},
		{[]string{"agy", "vibe"}, "vibe"},
		{[]string{"agy"}, "agy"},
		{[]string{"agy", "claude", "opencode"}, "claude"},
	} {
		if got := setupLeadName(c.clis); got != c.want {
			t.Errorf("setupLeadName(%v) = %q, want %q", c.clis, got, c.want)
		}
	}
}

func TestSetup(t *testing.T) {
	t.Run("writes one worker per CLI found on PATH", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		stdout, _, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, want 0:\n%s", code, stdout)
		}
		path := setupConfigPath(configHome)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("config not written: %v", err)
		}
		text := string(data)
		// the comment block explains the keys and tells the user to set models and tiers
		for _, want := range []string{"#", "name", "cli", "model", "args", "tier", "parallel", "free", "lead"} {
			if !strings.Contains(text, want) {
				t.Errorf("config lacks %q:\n%s", want, text)
			}
		}
		// the written config loads and validates
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("written config does not load: %v\n%s", err, text)
		}
		if len(cfg.Workers) != 2 {
			t.Fatalf("workers: %+v", cfg.Workers)
		}
		// cheap first (the default worker), and the lead is claude
		if cfg.Workers[0].Name != "vibe" || cfg.Lead != "claude" {
			t.Errorf("first worker %q, lead %q; want vibe, claude", cfg.Workers[0].Name, cfg.Lead)
		}
		if !strings.Contains(stdout, "lead: claude") {
			t.Errorf("stdout lacks the lead:\n%s", stdout)
		}
		want := map[string]config.Worker{
			"vibe":   {Name: "vibe", CLI: "vibe", Tier: "cheap", Parallel: 2},
			"claude": {Name: "claude", CLI: "claude", Tier: "scarce", Parallel: 2},
		}
		for _, w := range cfg.Workers {
			wm, ok := want[w.Name]
			if !ok {
				t.Errorf("unexpected worker %+v", w)
				continue
			}
			if w.CLI != wm.CLI || w.Tier != wm.Tier || w.Parallel != wm.Parallel {
				t.Errorf("worker %s: %+v, want cli %q tier %q parallel %d", w.Name, w, wm.CLI, wm.Tier, wm.Parallel)
			}
		}
		// the output says what was written and suggests baton doctor
		for _, want := range []string{path, "vibe", "claude", "baton doctor"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stdout lacks %q:\n%s", want, stdout)
			}
		}
		// a second run refuses to overwrite: everything found is already configured
		stdout, _, code = runMain(t, "setup")
		if code != 1 {
			t.Errorf("second run: code %d, want 1", code)
		}
		if !strings.Contains(stdout, "already configured") {
			t.Errorf("second run stdout:\n%s", stdout)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != text {
			t.Errorf("second run rewrote the config:\n%s", after)
		}
	})

	t.Run("existing config is not overwritten", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		path := setupConfigPath(configHome)
		existing := "[[worker]]\nname = \"vibe\"\ncli = \"vibe\"\ntier = \"cheap\"\nparallel = 1\n"
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runMain(t, "setup")
		if code != 1 {
			t.Errorf("code %d, want 1", code)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != existing {
			t.Errorf("config was overwritten:\n%s", data)
		}
		// claude is on PATH but not configured: setup prints the worker it would add
		if !strings.Contains(stdout+stderr, "claude") {
			t.Errorf("output lacks the would-add worker:\n%s%s", stdout, stderr)
		}
		if strings.Contains(stdout, "wrote") {
			t.Errorf("stdout claims a write:\n%s", stdout)
		}
	})

	t.Run("no known CLIs on PATH", func(t *testing.T) {
		configHome := setupSetup(t)
		_, stderr, code := runMain(t, "setup")
		if code != 1 {
			t.Errorf("code %d, want 1", code)
		}
		if !strings.Contains(stderr, "no known agent CLIs") {
			t.Errorf("stderr:\n%s", stderr)
		}
		if _, err := os.Stat(setupConfigPath(configHome)); !os.IsNotExist(err) {
			t.Errorf("config file written: %v", err)
		}
	})

	// robustness C2 item 1: a broken existing config must not dead `baton setup`.
	// Setup runs, says the file exists and cannot be parsed (the load error), lists
	// every CLI found as "would add", and exits 1 without writing.
	t.Run("broken existing config", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		path := setupConfigPath(configHome)
		broken := "[[worker]]\nname = \"vibe\"\ncli = \"vibe\"\nparalle = 3\n"
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runMain(t, "setup")
		if code != 1 {
			t.Errorf("code %d, want 1", code)
		}
		// the parse error is printed
		if !strings.Contains(stdout+stderr, "unknown key") {
			t.Errorf("output lacks the parse error:\n%s%s", stdout, stderr)
		}
		if !strings.Contains(stdout, "cannot be parsed") {
			t.Errorf("stdout lacks the cannot-be-parsed line:\n%s", stdout)
		}
		// every CLI found is listed as would-add
		if !strings.Contains(stdout, "would add") {
			t.Errorf("stdout lacks the would-add list:\n%s", stdout)
		}
		for _, cli := range []string{"vibe", "claude"} {
			if !strings.Contains(stdout, cli) {
				t.Errorf("stdout lacks the would-add worker %q:\n%s", cli, stdout)
			}
		}
		if strings.Contains(stdout, "wrote") {
			t.Errorf("stdout claims a write:\n%s", stdout)
		}
		// the file is unchanged
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != broken {
			t.Errorf("config was overwritten:\n%s", data)
		}
	})

	t.Run("takes no arguments", func(t *testing.T) {
		setupSetup(t, "vibe")
		_, _, code := runMain(t, "setup", "extra")
		if code != 2 {
			t.Errorf("code %d, want 2", code)
		}
	})
}

// interactiveSetup swaps the interactive setup's package vars for the test: setupIn
// reads the given answers, setupOut is captured into the returned buffer, stdin counts
// as a terminal, and setupProbe is the given fake (nil: every CLI passes).
func interactiveSetup(t *testing.T, input string, probe func(config.Worker) probeResult) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	oldIn, oldOut, oldTerm, oldProbe := setupIn, setupOut, stdinIsTerminal, setupProbe
	setupIn = strings.NewReader(input)
	setupOut = &out
	stdinIsTerminal = func() bool { return true }
	if probe == nil {
		probe = func(config.Worker) probeResult { return probeResult{ok: true} }
	}
	setupProbe = probe
	t.Cleanup(func() {
		setupIn, setupOut, stdinIsTerminal, setupProbe = oldIn, oldOut, oldTerm, oldProbe
	})
	return &out
}

// probeRecorder is a fake setupProbe that records the workers it was called with
// (probes run concurrently, hence the mutex) and fails the CLIs named in fail with the
// given message.
type probeRecorder struct {
	mu      sync.Mutex
	workers []config.Worker
	fail    map[string]string
}

func (p *probeRecorder) probe(w config.Worker) probeResult {
	p.mu.Lock()
	p.workers = append(p.workers, w)
	p.mu.Unlock()
	if msg, bad := p.fail[w.CLI]; bad {
		return probeResult{ok: false, msg: msg}
	}
	return probeResult{ok: true, msg: "ok"}
}

func (p *probeRecorder) calls() []config.Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]config.Worker(nil), p.workers...)
}

// loadSetupConfig reads the written config file back through config.Load.
func loadSetupConfig(t *testing.T, configHome string) config.Config {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("written config does not load: %v", err)
	}
	if _, err := os.Stat(setupConfigPath(configHome)); err != nil {
		t.Fatalf("config file not written: %v", err)
	}
	return cfg
}

func TestSetupInteractive(t *testing.T) {
	t.Run("all answered: tiers, skips, lead and worker order in the written file", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude", "agy")
		rec := &probeRecorder{}
		// found order is cheap first: vibe, agy, claude. vibe answers small (scarce),
		// agy is skipped, claude answers large (cheap); the lead is chosen as vibe.
		out := interactiveSetup(t, "y\nsmall\nskip\nlarge\nvibe\n", rec.probe)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "vibe" {
			t.Errorf("lead %q, want vibe", cfg.Lead)
		}
		// cheap first then scarce, each in the found order: claude (cheap) before
		// vibe (scarce), although vibe was found first; agy was skipped.
		want := []config.Worker{
			{Name: "claude", CLI: "claude", Tier: "cheap", Parallel: 2},
			{Name: "vibe", CLI: "vibe", Tier: "scarce", Parallel: 2},
		}
		if len(cfg.Workers) != len(want) {
			t.Fatalf("workers: %+v", cfg.Workers)
		}
		for i, w := range cfg.Workers {
			if w.Name != want[i].Name || w.CLI != want[i].CLI || w.Tier != want[i].Tier || w.Parallel != want[i].Parallel {
				t.Errorf("worker %d: %+v, want %+v", i, w, want[i])
			}
		}
		data, err := os.ReadFile(setupConfigPath(configHome))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, "from your answers") {
			t.Errorf("the header's last sentence does not say the tiers came from the answers:\n%s", text)
		}
		if strings.Contains(text, `name = "agy"`) {
			t.Errorf("the skipped CLI is in the file:\n%s", text)
		}
		// the dialogue
		for _, want := range []string{
			"Found these agent CLIs: vibe, agy, claude.",
			"  vibe: ok", "  agy: ok", "  claude: ok",
			"  vibe [L/s/skip]: ", "  agy [l/S/skip]: ", "  claude [l/S/skip]: ",
			"Which one do you talk to (the lead)? vibe, claude [claude]: ",
			"Wrote " + setupConfigPath(configHome) + ": claude (cheap), vibe (scarce); lead vibe.",
			"Start with: baton",
			"Local models, other models or changes later: ask your lead",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("setup output lacks %q:\n%s", want, out)
			}
		}
		// every found CLI was probed at once, one worker per CLI
		calls := rec.calls()
		if len(calls) != 3 {
			t.Fatalf("probe calls: %+v", calls)
		}
		seen := map[string]config.Worker{}
		for _, w := range calls {
			seen[w.CLI] = w
		}
		for _, cli := range []string{"vibe", "agy", "claude"} {
			w, ok := seen[cli]
			if !ok {
				t.Errorf("no probe call for %s", cli)
				continue
			}
			if w.Name != cli || w.CLI != cli || w.Tier != setupTier(cli) || w.Parallel != 1 {
				t.Errorf("probe worker for %s: %+v, want name=cli=%s tier=%s parallel=1", cli, w, cli, setupTier(cli))
			}
		}
	})

	t.Run("probes declined: no probe is called, every CLI found is asked about", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		rec := &probeRecorder{}
		// "n" declines the probes; empty answers take the defaults from there.
		out := interactiveSetup(t, "n\n\n\n\n", rec.probe)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		if calls := rec.calls(); len(calls) != 0 {
			t.Errorf("probe called despite the decline: %+v", calls)
		}
		for _, want := range []string{"  vibe [L/s/skip]: ", "  claude [l/S/skip]: "} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("setup output lacks the allowance question %q:\n%s", want, out)
			}
		}
		if strings.Contains(out.String(), "not working") {
			t.Errorf("setup output has a probe failure although probes were declined:\n%s", out)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "claude" || len(cfg.Workers) != 2 ||
			cfg.Workers[0].Name != "vibe" || cfg.Workers[0].Tier != "cheap" ||
			cfg.Workers[1].Name != "claude" || cfg.Workers[1].Tier != "scarce" {
			t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
		}
	})

	t.Run("a failing probe drops that CLI and lists it as Not added", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude", "codex")
		rec := &probeRecorder{fail: map[string]string{"codex": "Error: Not logged in. Run `codex login`."}}
		// found order: vibe, claude, codex. codex fails its probe; the rest take defaults.
		out := interactiveSetup(t, "y\n\n\n\n", rec.probe)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		for _, want := range []string{
			"  codex: not working: Error: Not logged in. Run `codex login`.",
			"Not added: codex (not working). Fix it, then add it to the file or ask your lead.",
			"Which one do you talk to (the lead)? vibe, claude [claude]: ",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("setup output lacks %q:\n%s", want, out)
			}
		}
		// the failed CLI is dropped from the rest of the dialogue
		if strings.Contains(out.String(), "  codex [l/S/skip]: ") {
			t.Errorf("the failed CLI was asked about anyway:\n%s", out)
		}
		cfg := loadSetupConfig(t, configHome)
		if len(cfg.Workers) != 2 || cfg.Workers[0].Name != "vibe" || cfg.Workers[1].Name != "claude" {
			t.Errorf("workers: %+v", cfg.Workers)
		}
		data, err := os.ReadFile(setupConfigPath(configHome))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `name = "codex"`) {
			t.Errorf("the failed CLI is in the file:\n%s", data)
		}
	})

	t.Run("empty answers take the defaults", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		rec := &probeRecorder{}
		// all empty: the probe question's default is yes, allowances and lead default.
		out := interactiveSetup(t, "\n\n\n\n", rec.probe)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		if calls := rec.calls(); len(calls) != 2 {
			t.Errorf("probe calls: %+v, want one per CLI (the [Y/n] default is yes)", calls)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "claude" || len(cfg.Workers) != 2 ||
			cfg.Workers[0].Name != "vibe" || cfg.Workers[0].Tier != "cheap" ||
			cfg.Workers[1].Name != "claude" || cfg.Workers[1].Tier != "scarce" {
			t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
		}
	})

	t.Run("invalid answers are re-asked, at most 3 times then the default", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		// vibe: invalid, then "s" (scarce). claude: 3 invalid, then the default
		// (scarce). lead: 3 unknown names, then the default (claude).
		out := interactiveSetup(t, "n\nbogus\ns\nbogus\nbogus\nbogus\nnope\nnope\nnope\n", nil)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		if n := strings.Count(out.String(), "  vibe [L/s/skip]: "); n != 2 {
			t.Errorf("vibe asked %d times, want 2 (re-ask after the invalid answer):\n%s", n, out)
		}
		if n := strings.Count(out.String(), "  claude [l/S/skip]: "); n != 3 {
			t.Errorf("claude asked %d times, want 3 (at most 3, then the default):\n%s", n, out)
		}
		if n := strings.Count(out.String(), "Which one do you talk to (the lead)?"); n != 3 {
			t.Errorf("lead asked %d times, want 3:\n%s", n, out)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "claude" || len(cfg.Workers) != 2 ||
			cfg.Workers[0].Name != "vibe" || cfg.Workers[0].Tier != "scarce" ||
			cfg.Workers[1].Name != "claude" || cfg.Workers[1].Tier != "scarce" {
			t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
		}
	})

	t.Run("EOF uses the defaults, and does not hang or fail", func(t *testing.T) {
		t.Run("EOF at the first question", func(t *testing.T) {
			configHome := setupSetup(t, "vibe", "claude")
			rec := &probeRecorder{}
			out := interactiveSetup(t, "", rec.probe)
			_, stderr, code := runMain(t, "setup")
			if code != 0 {
				t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
			}
			// EOF takes the [Y/n] default: the probes run, then every later
			// question takes its default.
			if calls := rec.calls(); len(calls) != 2 {
				t.Errorf("probe calls: %+v, want one per CLI", calls)
			}
			cfg := loadSetupConfig(t, configHome)
			if cfg.Lead != "claude" || len(cfg.Workers) != 2 ||
				cfg.Workers[0].Tier != "cheap" || cfg.Workers[1].Tier != "scarce" {
				t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
			}
		})
		t.Run("EOF after declining the probes", func(t *testing.T) {
			configHome := setupSetup(t, "vibe", "claude")
			rec := &probeRecorder{}
			out := interactiveSetup(t, "n\n", rec.probe)
			_, stderr, code := runMain(t, "setup")
			if code != 0 {
				t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
			}
			if calls := rec.calls(); len(calls) != 0 {
				t.Errorf("probe called despite the decline: %+v", calls)
			}
			cfg := loadSetupConfig(t, configHome)
			if cfg.Lead != "claude" || len(cfg.Workers) != 2 {
				t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
			}
		})
	})

	t.Run("one kept CLI skips the lead question", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		// vibe is skipped, claude takes the default: only claude is left.
		out := interactiveSetup(t, "n\nskip\n\n", nil)
		_, stderr, code := runMain(t, "setup")
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		if strings.Contains(out.String(), "Which one do you talk to") {
			t.Errorf("the lead was asked although only one CLI is kept:\n%s", out)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "claude" || len(cfg.Workers) != 1 || cfg.Workers[0].Name != "claude" {
			t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
		}
	})

	t.Run("nothing kept: error, no file", func(t *testing.T) {
		t.Run("everything skipped", func(t *testing.T) {
			configHome := setupSetup(t, "vibe", "claude")
			interactiveSetup(t, "n\nskip\nskip\n", nil)
			_, stderr, code := runMain(t, "setup")
			if code != 1 || !strings.Contains(stderr, "no agent CLI to set up; sign in to one (or install one) and run baton setup again") {
				t.Errorf("code %d, stderr %q", code, stderr)
			}
			if _, err := os.Stat(setupConfigPath(configHome)); !os.IsNotExist(err) {
				t.Errorf("config file written: %v", err)
			}
		})
		t.Run("every probe fails", func(t *testing.T) {
			configHome := setupSetup(t, "vibe", "claude")
			rec := &probeRecorder{fail: map[string]string{"vibe": "no vibe", "claude": "no claude"}}
			out := interactiveSetup(t, "y\n", rec.probe)
			_, stderr, code := runMain(t, "setup")
			if code != 1 || !strings.Contains(stderr, "no agent CLI to set up; sign in to one (or install one) and run baton setup again") {
				t.Errorf("code %d, stderr %q", code, stderr)
			}
			if _, err := os.Stat(setupConfigPath(configHome)); !os.IsNotExist(err) {
				t.Errorf("config file written: %v", err)
			}
			for _, want := range []string{"  vibe: not working: no vibe", "  claude: not working: no claude"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("setup output lacks %q:\n%s", want, out)
				}
			}
		})
	})
}

// TestSetupConfigTextGolden locks the non-interactive setup's file byte for byte: with
// no terminal the path must stay exactly today's.
func TestSetupConfigTextGolden(t *testing.T) {
	want := "# baton configuration: one [[worker]] entry per agent CLI.\n" +
		"# `baton doctor` checks it, `baton workers` lists it.\n" +
		"#\n" +
		"#   name      what --to and --as take; must match [a-z0-9-]+\n" +
		"#   cli       the adapter that runs the worker: agy, claude, codex, opencode, vibe\n" +
		"#   model     optional: the CLI's own default model otherwise\n" +
		"#   thinking  optional thinking level\n" +
		"#   args      optional extra arguments for the CLI\n" +
		"#   tier      free | cheap | scarce: the order routing tries workers in\n" +
		"#   parallel  how many runs at once, across every lead on the machine\n" +
		"#   lead      top-level key, not a worker key: the worker `baton` and `baton lead` start (default: the first worker)\n" +
		"#\n" +
		"# Set each worker's model and tier to what you pay for: a CLI on a local model\n" +
		"# is free. This file was written by `baton setup`: one worker per CLI found on\n" +
		"# PATH, tier cheap for vibe and scarce for the others, parallel 2.\n" +
		"\n" +
		"lead = \"claude\"\n" +
		"\n" +
		"[[worker]]\n" +
		"name = \"vibe\"\n" +
		"cli = \"vibe\"\n" +
		"tier = \"cheap\"\n" +
		"parallel = 2\n" +
		"\n" +
		"[[worker]]\n" +
		"name = \"claude\"\n" +
		"cli = \"claude\"\n" +
		"tier = \"scarce\"\n" +
		"parallel = 2\n"
	if got := setupConfigText([]string{"vibe", "claude"}); got != want {
		t.Errorf("setupConfigText changed:\n got:\n%s\nwant:\n%s", got, want)
	}
}

// TestPlainBatonNoConfig is plain `baton` (the lead command) with no config file: with
// a person at the terminal it runs the interactive setup first and then starts the
// lead; without one it refuses. Every other command keeps config.Load's default worker.
func TestPlainBatonNoConfig(t *testing.T) {
	t.Run("terminal: setup runs, then the lead starts", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude")
		rec := &probeRecorder{}
		// probes yes (all ok), vibe large, claude small, lead chosen as vibe.
		out := interactiveSetup(t, "y\nl\ns\nvibe\n", rec.probe)
		call := captureExecLead(t)
		stdout, stderr, code := runMain(t)
		if code != 0 {
			t.Fatalf("code %d, stderr %s, setup output:\n%s", code, stderr, out)
		}
		if !strings.Contains(stdout, "No baton config yet; setting up first.") {
			t.Errorf("stdout lacks the setting-up line:\n%s", stdout)
		}
		// the lead the user chose is the CLI baton exec's
		if len(call.argv) == 0 || call.argv[0] != "vibe" || filepath.Base(call.path) != "vibe" {
			t.Errorf("execLead called with path %q argv %q, want the chosen lead vibe", call.path, call.argv)
		}
		cfg := loadSetupConfig(t, configHome)
		if cfg.Lead != "vibe" || len(cfg.Workers) != 2 {
			t.Errorf("config: lead %q workers %+v", cfg.Lead, cfg.Workers)
		}
		if !strings.Contains(out.String(), "Wrote "+setupConfigPath(configHome)) {
			t.Errorf("setup output lacks the Wrote line:\n%s", out)
		}
	})

	t.Run("terminal but setup fails: setup's error, no lead", func(t *testing.T) {
		setupSetup(t, "vibe", "claude")
		rec := &probeRecorder{fail: map[string]string{"vibe": "no vibe", "claude": "no claude"}}
		interactiveSetup(t, "y\n", rec.probe)
		call := captureExecLead(t)
		_, stderr, code := runMain(t)
		if code != 1 || !strings.Contains(stderr, "no agent CLI to set up") {
			t.Errorf("code %d, stderr %q", code, stderr)
		}
		if call.path != "" {
			t.Errorf("execLead called with %q", call.path)
		}
	})

	t.Run("without a terminal: the error, and execLead not called", func(t *testing.T) {
		configHome := setupSetup(t, "vibe", "claude") // pins stdinIsTerminal to false
		call := captureExecLead(t)
		_, stderr, code := runMain(t)
		if code != 1 || !strings.Contains(stderr, "no config yet: run baton setup first") {
			t.Errorf("code %d, stderr %q", code, stderr)
		}
		if call.path != "" {
			t.Errorf("execLead called with %q", call.path)
		}
		if _, err := os.Stat(setupConfigPath(configHome)); !os.IsNotExist(err) {
			t.Errorf("config file written: %v", err)
		}
		// `baton lead --as WORKER` is the same lead command
		_, stderr, code = runMain(t, "lead", "--as", "vibe")
		if code != 1 || !strings.Contains(stderr, "no config yet: run baton setup first") {
			t.Errorf("lead --as: code %d, stderr %q", code, stderr)
		}
		// every other command keeps today's behaviour with no file: the default worker
		stdout, _, code := runMain(t, "workers")
		if code != 0 || !strings.Contains(stdout, "mistral") {
			t.Errorf("workers with no config: code %d\n%s", code, stdout)
		}
	})
}

// TestIsTerminal: /dev/null and a pipe are not terminals (the old character-device check
// took /dev/null for one).
func TestIsTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if isTerminal(null.Fd()) {
		t.Error("/dev/null counted as a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(r.Fd()) {
		t.Error("a pipe counted as a terminal")
	}
}

func TestProbePrefixRE(t *testing.T) {
	got := probePrefixRE.ReplaceAllString("probe codex (1220-231036-probe-2): 0s: failed: Error: Not logged in.", "")
	if got != "failed: Error: Not logged in." {
		t.Errorf("got %q", got)
	}
}
