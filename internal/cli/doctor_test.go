package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupDoctor points the state, config and home dirs at temp dirs, puts a fake git and
// bwrap on PATH (doctor only looks them up), and writes the given config text.
func setupDoctor(t *testing.T, configText string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	for _, name := range []string{"git", "bwrap"} {
		path := filepath.Join(bin, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	if configText != "" {
		cfgDir := filepath.Join(configHome, "baton")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(configText), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDoctor(t *testing.T) {
	t.Run("fake cli and a missing one", func(t *testing.T) {
		t.Setenv("BATON_FAKE_CLI", "1")
		setupDoctor(t, fmt.Sprintf("[[worker]]\nname = \"fake\"\ncli = \"vibe\"\ncommand = %q\n\n[[worker]]\nname = \"missing\"\ncli = \"vibe\"\n", os.Args[0]))
		stdout, _, code := runMain(t, "doctor")
		if code != 1 {
			t.Errorf("code %d, want 1:\n%s", code, stdout)
		}
		for _, want := range []string{
			"ok   config:", "ok   git:", "ok   bwrap:",
			"ok   worker fake:", "fake-cli 1.0",
			`FAIL worker missing: "vibe" not found or not executable`,
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stdout lacks %q:\n%s", want, stdout)
			}
		}
	})

	t.Run("all checks pass", func(t *testing.T) {
		t.Setenv("BATON_FAKE_CLI", "1")
		setupDoctor(t, fmt.Sprintf("[[worker]]\nname = \"fake\"\ncli = \"vibe\"\ncommand = %q\n", os.Args[0]))
		stdout, _, code := runMain(t, "doctor")
		if code != 0 {
			t.Errorf("code %d, want 0:\n%s", code, stdout)
		}
		if strings.Contains(stdout, "FAIL") {
			t.Errorf("stdout:\n%s", stdout)
		}
	})

	t.Run("broken config is a failed check, not a dead command", func(t *testing.T) {
		setupDoctor(t, "[[worker]]\nname = \"Bad Name\"\ncli = \"vibe\"\n")
		stdout, _, code := runMain(t, "doctor")
		if code != 1 {
			t.Errorf("code %d, want 1:\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL config:") {
			t.Errorf("stdout lacks the failed config check:\n%s", stdout)
		}
		// the other checks still ran
		if !strings.Contains(stdout, "ok   git:") || !strings.Contains(stdout, "ok   bwrap:") {
			t.Errorf("stdout:\n%s", stdout)
		}
		if strings.Contains(stdout, "ok   worker") || strings.Contains(stdout, "FAIL worker") {
			t.Errorf("worker checks ran without a config:\n%s", stdout)
		}
	})

	t.Run("no config file: defaults", func(t *testing.T) {
		setupDoctor(t, "")
		stdout, _, code := runMain(t, "doctor")
		// the default worker is mistral (vibe), not on the fake PATH
		if code != 1 || !strings.Contains(stdout, "no config file, defaults") ||
			!strings.Contains(stdout, `FAIL worker mistral: "vibe" not found or not executable`) {
			t.Errorf("code %d:\n%s", code, stdout)
		}
	})

	t.Run("takes no arguments", func(t *testing.T) {
		setupDoctor(t, "")
		_, _, code := runMain(t, "doctor", "extra")
		if code != 2 {
			t.Errorf("code %d, want 2", code)
		}
	})
}
