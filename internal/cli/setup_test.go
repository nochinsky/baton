package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/config"
)

// setupSetup points the state, config and home dirs at temp dirs and puts a fake
// executable named after each given CLI on PATH (setup only looks them up).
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
