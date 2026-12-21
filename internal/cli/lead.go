package cli

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/guide"
)

// execLead is how the lead's CLI replaces the baton process (syscall.Exec): the lead is
// the user's own session in this terminal, not a child baton waits on, so keyboard,
// colours and the CLI's own commands behave as when the user starts it by hand. Tests
// replace it.
var execLead = syscall.Exec

// cmdGuide prints the lead's guide with the current workers table: for a lead the user
// started by hand and tells to read it ("run `baton guide` and follow it").
func cmdGuide(cfg config.Config, args []string) error {
	if len(args) == 1 && args[0] == "setup" {
		fmt.Print(guide.Setup())
		return nil
	}
	if len(args) > 0 {
		return usageError{"guide takes no arguments, or `setup`"}
	}
	fmt.Print(guide.Text(workersTable(cfg), ""))
	return nil
}

// cmdLead starts the lead: the chosen worker's CLI as an interactive session in this
// terminal, already told it is the lead and how to use the workers. baton replaces
// itself with the CLI; the lead is NOT sandboxed — it is the user's own session, with
// the CLI's own permission prompts. Everything after `--` in args goes to the CLI
// unchanged, appended after the adapter's own arguments (Main has already rewritten a
// leading `baton -- ARGS` to `baton lead -- ARGS`).
func cmdLead(cfg config.Config, args []string) error {
	var passThrough []string
	if i := slices.Index(args, "--"); i >= 0 {
		passThrough = args[i+1:]
		args = args[:i]
	}
	fs := flag.NewFlagSet("baton lead", flag.ContinueOnError)
	as := fs.String("as", "", "worker to start as the lead for this session")
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{"lead takes no arguments besides --as WORKER"}
	}
	w, err := leadWorker(cfg, *as)
	if err != nil {
		return err
	}
	a, err := adapter.For(w.CLI)
	if err != nil {
		return err
	}
	dir, err := leadDir()
	if err != nil {
		return err
	}
	text := guide.Text(workersTable(cfg), leadSelf(w))
	guideFile := filepath.Join(dir, "guide.md")
	if err := os.WriteFile(guideFile, []byte(text), 0o644); err != nil {
		return err
	}
	argv, env, err := a.Lead(adapter.LeadRun{
		GuideFile: guideFile,
		GuideText: text,
		Dir:       dir,
		Model:     w.Model,
		Thinking:  w.Thinking,
		Args:      w.Args,
	})
	if err != nil {
		return err
	}
	// The arguments after `--` go last, after the adapter's own, unchanged.
	argv = append(argv, passThrough...)
	command := w.Command
	if command == "" {
		command = a.Name()
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return fmt.Errorf("worker %q: %q not found on PATH", w.Name, command)
	}
	// argv[0] is the command as configured, as a shell's PATH lookup passes it; the
	// resolved path is the program exec'd.
	if err := execLead(path, append([]string{command}, argv...), mergeEnv(env)); err != nil {
		return fmt.Errorf("could not start %s: %v", path, err)
	}
	return nil
}

// leadSelf names the lead's own line of the workers table for the guide, so the lead
// knows its own tier and which worker shares its plan.
func leadSelf(w config.Worker) string {
	return fmt.Sprintf("`%s` in this table (%s, tier %s): a task you give it runs on your own plan", w.Name, w.CLI, w.Tier)
}

// leadWorker picks the worker to start as the lead: --as, else the config's lead (the
// first worker when unset).
func leadWorker(cfg config.Config, as string) (config.Worker, error) {
	if as != "" {
		return findWorker(cfg, as)
	}
	return cfg.LeadWorker(), nil
}

// leadDir makes a fresh private directory for this lead session, StateDir()/lead/<pid>,
// removing the directories of leads whose pid is no longer running (a lead that was
// exec'd away or killed leaves its directory behind).
func leadDir() (string, error) {
	state, err := config.StateDir()
	if err != nil {
		return "", err
	}
	root := filepath.Join(state, "lead")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // not a pid directory: left alone
		}
		if !pidRunning(pid) {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
	dir := filepath.Join(root, strconv.Itoa(os.Getpid()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// pidRunning reports whether a process with the pid exists (signal 0: no signal is
// sent; EPERM means it exists but is not ours to signal).
func pidRunning(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// mergeEnv returns os.Environ() with the adapter's variables added, replacing any
// existing value for the same key: a duplicate would leave the process reading the old
// value.
func mergeEnv(extra map[string]string) []string {
	env := os.Environ()
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		prefix := k + "="
		replaced := false
		for i, e := range env {
			if strings.HasPrefix(e, prefix) {
				env[i] = prefix + extra[k]
				replaced = true
				break
			}
		}
		if !replaced {
			env = append(env, prefix+extra[k])
		}
	}
	return env
}
