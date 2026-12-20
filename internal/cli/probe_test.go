package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/adapter"
)

// The probe fakes play worker CLIs whose report is fixed: probeok answers "OK" with a
// done status, probenook answers done without the word OK, probefail exits non-zero
// with an error on stderr. They parse the vibe adapter's --output-dir to write a
// minimal export.json, like fakeVibe does.
func init() {
	fakeCLIs["probeok"] = func() int { return fakeProbe("OK\nSTATUS: done\n", "") }
	fakeCLIs["probenook"] = func() int { return fakeProbe("STATUS: done\n", "") }
	fakeCLIs["probefail"] = func() int { return fakeProbe("", "probe fake: not logged in\n") }
}

// fakeProbe plays a worker CLI for the doctor --probe tests: --version prints a version
// line; a run writes a minimal export.json into --output-dir, prints report on stdout,
// and when stderrText is set, prints it on stderr and exits 1.
func fakeProbe(report, stderrText string) int {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("probe-fake 1.0")
		return 0
	}
	var outputDir string
	for i := 0; i < len(args); i++ {
		if args[i] == "--output-dir" && i+1 < len(args) {
			i++
			outputDir = args[i]
		}
	}
	if outputDir != "" {
		os.MkdirAll(outputDir, 0o755)
		data, _ := json.Marshal(map[string]any{
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
			"stop_reason": "end_turn",
		})
		os.WriteFile(filepath.Join(outputDir, "export.json"), data, 0o644)
	}
	if report != "" {
		fmt.Print(report)
	}
	if stderrText != "" {
		fmt.Fprint(os.Stderr, stderrText)
		return 1
	}
	return 0
}

// setupDoctorProbe points the state, config and home dirs at temp dirs, puts a fake git and
// bwrap on PATH (doctor only looks them up), configures one worker per spec (name, fake
// CLI symlink name; the cli is always vibe so the vibe adapter formats and parses the
// run), and replaces the sandbox with a pass-through.
func setupDoctorProbe(t *testing.T, workers ...[2]string) string {
	t.Helper()
	stateDir := t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	for _, name := range []string{"git", "bwrap"} {
		path := filepath.Join(bin, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfgDir := filepath.Join(configHome, "baton")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var toml strings.Builder
	for _, w := range workers {
		fmt.Fprintf(&toml, "[[worker]]\nname = %q\ncli = \"vibe\"\ncommand = %q\nparallel = 2\n\n", w[0], fakeCLICommand(t, w[1]))
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml.String()), 0o644); err != nil {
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

func TestDoctorProbe(t *testing.T) {
	t.Run("two workers answer OK: both ok, exit 0", func(t *testing.T) {
		state := setupDoctorProbe(t, [2]string{"alpha", "probeok"}, [2]string{"beta", "probeok"})
		stdout, _, code := runMain(t, "doctor", "--probe")
		if code != 0 {
			t.Errorf("code %d, want 0:\n%s", code, stdout)
		}
		for _, want := range []string{"ok   probe alpha:", "ok   probe beta:"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stdout lacks %q:\n%s", want, stdout)
			}
		}
		if strings.Contains(stdout, "FAIL") {
			t.Errorf("stdout has a FAIL line:\n%s", stdout)
		}
		// each probe is an ordinary explore run, titled probe
		ids := runIDs(t, state)
		if len(ids) != 2 {
			t.Fatalf("runs: %v", ids)
		}
		for _, id := range ids {
			if !strings.Contains(id, "-probe") {
				t.Errorf("run id %q does not contain -probe", id)
			}
			res := loadResult(t, state, id)
			if res["mode"] != "explore" || res["status"] != "done" {
				t.Errorf("result: %v", res)
			}
		}
	})

	t.Run("a worker whose fake fails: FAIL line with its id, exit 1", func(t *testing.T) {
		state := setupDoctorProbe(t, [2]string{"good", "probeok"}, [2]string{"bad", "probefail"})
		stdout, _, code := runMain(t, "doctor", "--probe")
		if code != 1 {
			t.Errorf("code %d, want 1:\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "ok   probe good:") {
			t.Errorf("stdout lacks the ok line:\n%s", stdout)
		}
		// the FAIL line names the worker, its run id, and the error
		var failLine string
		for _, l := range strings.Split(stdout, "\n") {
			if strings.Contains(l, "FAIL probe bad") {
				failLine = l
			}
		}
		if failLine == "" {
			t.Fatalf("stdout lacks a FAIL probe bad line:\n%s", stdout)
		}
		ids := runIDs(t, state)
		if len(ids) != 2 {
			t.Fatalf("runs: %v", ids)
		}
		var badID string
		for _, id := range ids {
			if res := loadResult(t, state, id); res["worker"] == "bad" {
				badID = id
			}
		}
		if badID == "" {
			t.Fatal("no run for worker bad")
		}
		if !strings.Contains(failLine, "("+badID+")") {
			t.Errorf("FAIL line lacks the run id %q:\n%s", badID, failLine)
		}
		if !strings.Contains(failLine, "not logged in") {
			t.Errorf("FAIL line lacks the error:\n%s", failLine)
		}
	})

	t.Run("a worker that answers without OK: FAIL", func(t *testing.T) {
		setupDoctorProbe(t, [2]string{"alpha", "probenook"})
		stdout, _, code := runMain(t, "doctor", "--probe")
		if code != 1 {
			t.Errorf("code %d, want 1:\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL probe alpha") {
			t.Errorf("stdout lacks the FAIL line:\n%s", stdout)
		}
	})

	t.Run("doctor without --probe runs no worker", func(t *testing.T) {
		state := setupDoctorProbe(t, [2]string{"alpha", "probeok"})
		stdout, _, code := runMain(t, "doctor")
		if code != 0 {
			t.Errorf("code %d, want 0:\n%s", code, stdout)
		}
		if strings.Contains(stdout, "ok   probe") || strings.Contains(stdout, "FAIL probe") {
			t.Errorf("stdout has a probe line:\n%s", stdout)
		}
		entries, err := os.ReadDir(filepath.Join(state, "baton", "runs"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("runs created without --probe: %v", entries)
		}
	})

	t.Run("doctor --bogus is a usage error", func(t *testing.T) {
		setupDoctorProbe(t, [2]string{"alpha", "probeok"})
		_, _, code := runMain(t, "doctor", "--bogus")
		if code != 2 {
			t.Errorf("code %d, want 2", code)
		}
	})
}
