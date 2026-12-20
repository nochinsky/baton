package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
)

// setupParallel is the parallel count `baton setup` gives every worker it writes.
const setupParallel = 2

// cmdSetup finds the known agent CLIs on PATH and writes config.toml (the file
// config.Load reads) with one worker per CLI found, named after the CLI: tier cheap
// for vibe, scarce for the others, cheap ones first, and the lead key set by
// setupLeadOrder. An existing config file is never overwritten: it
// prints the workers it would add that are not configured yet (by cli) and exits 1.
// Main exempts setup from the config load, so a broken config cannot dead the command:
// setup loads the config itself, and when the existing file cannot be parsed it says
// so, lists every CLI found as "would add" and exits 1 without writing.
func cmdSetup(args []string) error {
	if len(args) > 0 {
		return usageError{"setup takes no arguments"}
	}
	var found []string
	for _, name := range adapter.Names() {
		a, err := adapter.For(name)
		if err != nil {
			return err
		}
		if _, err := exec.LookPath(a.Name()); err == nil {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("no known agent CLIs found on PATH (looked for %s)", strings.Join(adapter.Names(), ", "))
	}
	// Cheap workers first: the first worker is what a run without --to gets.
	sort.SliceStable(found, func(i, j int) bool {
		return setupTier(found[i]) == "cheap" && setupTier(found[j]) != "cheap"
	})
	cfgDir, err := config.Dir()
	if err != nil {
		return err
	}
	path := filepath.Join(cfgDir, "config.toml")
	cfg, loadErr := config.Load()
	_, statErr := os.Stat(path)
	switch {
	case statErr == nil:
		if loadErr != nil {
			// The file exists but cannot be parsed: say so, list every CLI found
			// as "would add" (nothing can be confirmed configured), and leave the
			// file alone. Main prints the load error itself.
			fmt.Printf("%s exists but cannot be parsed; not overwriting it\n", path)
			fmt.Printf("would add these workers (on PATH):\n")
			for _, cli := range found {
				fmt.Printf("  %s\n", setupWorkerLine(cli))
			}
			return loadErr
		}
		configured := map[string]bool{}
		for _, w := range cfg.Workers {
			configured[w.CLI] = true
		}
		var missing []string
		for _, cli := range found {
			if !configured[cli] {
				missing = append(missing, cli)
			}
		}
		if len(missing) == 0 {
			fmt.Printf("every CLI found on PATH (%s) is already configured in %s\n", strings.Join(found, ", "), path)
		} else {
			fmt.Printf("would add these workers (on PATH, not yet configured in %s):\n", path)
			for _, cli := range missing {
				fmt.Printf("  %s\n", setupWorkerLine(cli))
			}
		}
		return fmt.Errorf("%s already exists; not overwriting it", path)
	case !os.IsNotExist(statErr):
		return statErr
	}
	if loadErr != nil {
		// No file to overwrite, but the load failed anyway: never write over a
		// config that could not be read.
		return loadErr
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(setupConfigText(found)), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s with %d workers:\n", path, len(found))
	for _, cli := range found {
		fmt.Printf("  %s\n", setupWorkerLine(cli))
	}
	fmt.Printf("lead: %s (plain `baton` starts it; change the lead key to pick another)\n", setupLeadName(found))
	fmt.Println("Set each worker's model and tier in that file (a CLI on a local model is free)," +
		" then run `baton doctor` to check it.")
	return nil
}

// setupWorkerLine describes the worker setup writes (or would add) for a CLI.
func setupWorkerLine(cli string) string {
	return fmt.Sprintf("%s (tier %s, parallel %d)", cli, setupTier(cli), setupParallel)
}

// setupTier is the tier setup gives a CLI's worker: cheap for vibe, scarce for the rest.
func setupTier(cli string) string {
	if cli == "vibe" {
		return "cheap"
	}
	return "scarce"
}

// setupLeadOrder is the order setup picks the lead in: the CLIs whose lead mode was
// checked in a real session first, Antigravity's (not yet checked) last.
var setupLeadOrder = []string{"claude", "codex", "opencode", "vibe", "agy"}

// setupLeadName is the lead setup writes: the first of setupLeadOrder found, else the first
// CLI found.
func setupLeadName(clis []string) string {
	for _, want := range setupLeadOrder {
		for _, cli := range clis {
			if cli == want {
				return cli
			}
		}
	}
	return clis[0]
}

// setupConfigText is the config file `baton setup` writes: a comment block explaining
// the worker keys, then one [[worker]] entry per CLI found.
func setupConfigText(clis []string) string {
	var b strings.Builder
	b.WriteString("# baton configuration: one [[worker]] entry per agent CLI.\n")
	b.WriteString("# `baton doctor` checks it, `baton workers` lists it.\n")
	b.WriteString("#\n")
	b.WriteString("#   name      what --to and --as take; must match [a-z0-9-]+\n")
	b.WriteString("#   cli       the adapter that runs the worker: " + strings.Join(adapter.Names(), ", ") + "\n")
	b.WriteString("#   model     optional: the CLI's own default model otherwise\n")
	b.WriteString("#   thinking  optional thinking level\n")
	b.WriteString("#   args      optional extra arguments for the CLI\n")
	b.WriteString("#   tier      free | cheap | scarce: the order routing tries workers in\n")
	b.WriteString("#   parallel  how many runs at once, across every lead on the machine\n")
	b.WriteString("#   lead      top-level key, not a worker key: the worker `baton` and `baton lead` start (default: the first worker)\n")
	b.WriteString("#\n")
	b.WriteString("# Set each worker's model and tier to what you pay for: a CLI on a local model\n")
	b.WriteString("# is free. This file was written by `baton setup`: one worker per CLI found on\n")
	b.WriteString("# PATH, tier cheap for vibe and scarce for the others, parallel 2.\n")
	b.WriteString("\n")
	fmt.Fprintf(&b, "lead = %q\n\n", setupLeadName(clis))
	for i, cli := range clis {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[[worker]]\nname = %q\ncli = %q\ntier = %q\nparallel = %d\n", cli, cli, setupTier(cli), setupParallel)
	}
	return b.String()
}
