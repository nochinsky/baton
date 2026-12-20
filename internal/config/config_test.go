package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsNoFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Workers) != 1 {
		t.Fatalf("workers: %v", cfg.Workers)
	}
	w := cfg.Workers[0]
	if w.Name != "mistral" || w.CLI != "vibe" || w.Tier != "cheap" || w.Parallel != 3 {
		t.Errorf("default worker: %+v", w)
	}
}

func TestDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if got := Dir(); got != filepath.Join(home, ".config", "baton") {
		t.Errorf("Dir: %s", got)
	}
	if got := StateDir(); got != filepath.Join(home, ".local", "state", "baton") {
		t.Errorf("StateDir: %s", got)
	}
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-cfg")
	t.Setenv("XDG_STATE_HOME", "/tmp/xdg-state")
	if got := Dir(); got != "/tmp/xdg-cfg/baton" {
		t.Errorf("Dir: %s", got)
	}
	if got := StateDir(); got != "/tmp/xdg-state/baton" {
		t.Errorf("StateDir: %s", got)
	}
}

func writeConfig(t *testing.T, text string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "baton"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "baton", "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestValidConfig(t *testing.T) {
	writeConfig(t, `
[[worker]]
name = "mistral"
cli = "vibe"
model = "mistral-5-0-flash"
thinking = "max"
tier = "scarce"
parallel = 2
command = "/opt/vibe"

[[worker]]
name = "local"
cli = "vibe"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Workers) != 2 {
		t.Fatalf("workers: %v", cfg.Workers)
	}
	w := cfg.Workers[0]
	if w.Name != "mistral" || w.Model != "mistral-5-0-flash" || w.Thinking != "max" ||
		w.Tier != "scarce" || w.Parallel != 2 || w.Command != "/opt/vibe" {
		t.Errorf("worker 1: %+v", w)
	}
	w = cfg.Workers[1]
	if w.Tier != "cheap" || w.Parallel != 1 {
		t.Errorf("worker 2 defaults: %+v", w)
	}
}

func TestValidation(t *testing.T) {
	for name, text := range map[string]string{
		"bad name":     "[[worker]]\nname = \"Mistral\"\ncli = \"vibe\"\n",
		"empty name":   "[[worker]]\ncli = \"vibe\"\n",
		"duplicate":    "[[worker]]\nname = \"a\"\ncli = \"vibe\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n",
		"unknown cli":  "[[worker]]\nname = \"a\"\ncli = \"codex\"\n",
		"bad tier":     "[[worker]]\nname = \"a\"\ncli = \"vibe\"\ntier = \"plenty\"\n",
		"bad parallel": "[[worker]]\nname = \"a\"\ncli = \"vibe\"\nparallel = -1\n",
		"no workers":   "title = \"x\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, text)
			if _, err := Load(); err == nil {
				t.Errorf("expected an error for %s", name)
			}
		})
	}
}
