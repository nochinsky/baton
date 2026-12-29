package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if got, err := Dir(); err != nil || got != filepath.Join(home, ".config", "baton") {
		t.Errorf("Dir: %s %v", got, err)
	}
	if got, err := StateDir(); err != nil || got != filepath.Join(home, ".local", "state", "baton") {
		t.Errorf("StateDir: %s %v", got, err)
	}
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-cfg")
	t.Setenv("XDG_STATE_HOME", "/tmp/xdg-state")
	if got, err := Dir(); err != nil || got != "/tmp/xdg-cfg/baton" {
		t.Errorf("Dir: %s %v", got, err)
	}
	if got, err := StateDir(); err != nil || got != "/tmp/xdg-state/baton" {
		t.Errorf("StateDir: %s %v", got, err)
	}
}

// TestDirsNoHome is robustness C1 item 6: with HOME unset and no XDG dir set, Dir and
// StateDir return an error instead of falling back to a relative path, which would
// write baton's config and state into the current directory. An XDG dir still wins.
func TestDirsNoHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if dir, err := Dir(); err == nil {
		t.Errorf("Dir with no HOME: %q, want an error", dir)
	}
	if dir, err := StateDir(); err == nil {
		t.Errorf("StateDir with no HOME: %q, want an error", dir)
	}
	if _, err := Load(); err == nil {
		t.Error("Load with no HOME and no XDG_CONFIG_HOME: want an error")
	}
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-cfg")
	t.Setenv("XDG_STATE_HOME", "/tmp/xdg-state")
	if dir, err := Dir(); err != nil || dir != "/tmp/xdg-cfg/baton" {
		t.Errorf("Dir with XDG_CONFIG_HOME: %q %v", dir, err)
	}
	if dir, err := StateDir(); err != nil || dir != "/tmp/xdg-state/baton" {
		t.Errorf("StateDir with XDG_STATE_HOME: %q %v", dir, err)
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

// TestUnknownKeys is fix 10: a key the config struct has no field for is a typo
// (paralle = 3), and Load fails instead of silently falling back to the default.
func TestUnknownKeys(t *testing.T) {
	writeConfig(t, "[[worker]]\nname = \"a\"\ncli = \"vibe\"\nparalle = 3\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "unknown key(s) in config.toml") {
		t.Errorf("typo'd key: %v", err)
	}
	// a key outside any worker is an error too
	writeConfig(t, "title = \"x\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "unknown key(s) in config.toml") {
		t.Errorf("top-level key: %v", err)
	}
	// a valid config still loads
	writeConfig(t, "[[worker]]\nname = \"a\"\ncli = \"vibe\"\nparallel = 2\n")
	cfg, err := Load()
	if err != nil || len(cfg.Workers) != 1 || cfg.Workers[0].Parallel != 2 {
		t.Errorf("valid config: %v %v", cfg, err)
	}
}

func TestValidation(t *testing.T) {
	for name, text := range map[string]string{
		"bad name":      "[[worker]]\nname = \"Mistral\"\ncli = \"vibe\"\n",
		"empty name":    "[[worker]]\ncli = \"vibe\"\n",
		"reserved name": "[[worker]]\nname = \"auto\"\ncli = \"vibe\"\n",
		"duplicate":     "[[worker]]\nname = \"a\"\ncli = \"vibe\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n",
		"unknown cli":   "[[worker]]\nname = \"a\"\ncli = \"nope\"\n",
		"bad tier":      "[[worker]]\nname = \"a\"\ncli = \"vibe\"\ntier = \"plenty\"\n",
		"bad parallel":  "[[worker]]\nname = \"a\"\ncli = \"vibe\"\nparallel = -1\n",
		"no workers":    "title = \"x\"\n",
		"bad lead":      "lead = \"nope\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, text)
			if _, err := Load(); err == nil {
				t.Errorf("expected an error for %s", name)
			}
		})
	}
}

// TestReservedNameAuto is milestone 6b: a worker named auto is invalid — --to auto picks
// the worker, so the name must stay unambiguous — and the error says it is reserved.
func TestReservedNameAuto(t *testing.T) {
	writeConfig(t, "[[worker]]\nname = \"auto\"\ncli = \"vibe\"\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("worker named auto: %v", err)
	}
}

// TestLeadWorker is milestone 5: the top-level lead key picks the worker `baton` and
// `baton lead` start; unset, it is the first worker.
func TestLeadWorker(t *testing.T) {
	// a lead naming no worker fails validation
	writeConfig(t, "lead = \"nope\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "lead") {
		t.Errorf("unknown lead: %v", err)
	}
	// a valid lead loads and LeadWorker picks that worker, not the first
	writeConfig(t, "lead = \"b\"\n[[worker]]\nname = \"a\"\ncli = \"vibe\"\n[[worker]]\nname = \"b\"\ncli = \"claude\"\n")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Lead != "b" {
		t.Errorf("Lead: %q", cfg.Lead)
	}
	if w := cfg.LeadWorker(); w.Name != "b" || w.CLI != "claude" {
		t.Errorf("LeadWorker: %+v", w)
	}
	// no lead key: the first worker
	writeConfig(t, "[[worker]]\nname = \"a\"\ncli = \"vibe\"\n[[worker]]\nname = \"b\"\ncli = \"claude\"\n")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if w := cfg.LeadWorker(); w.Name != "a" {
		t.Errorf("LeadWorker default: %+v", w)
	}
}

// TestReadable: a worker's readable paths are absolute or start at the home directory.
func TestReadable(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", home)
	load := func(paths string) (Config, error) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "baton"), 0o755); err != nil {
			t.Fatal(err)
		}
		text := "[[worker]]\nname = \"w\"\ncli = \"vibe\"\nreadable = " + paths + "\n"
		if err := os.WriteFile(filepath.Join(dir, "baton", "config.toml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load()
	}
	cfg, err := load(`["~/.oddtool", "/srv/tools/"]`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Workers[0].Readable, []string{filepath.Join(home, ".oddtool"), "/srv/tools"}; !slices.Equal(got, want) {
		t.Errorf("readable %q, want %q", got, want)
	}
	if _, err := load(`["tools"]`); err == nil {
		t.Error("a relative path was accepted")
	}
}
