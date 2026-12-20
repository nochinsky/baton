package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
)

// setupParallel is the parallel count `baton setup` gives every worker it writes.
const setupParallel = 2

// setupIn and setupOut are the interactive setup's input and output. Tests replace them.
var (
	setupIn  io.Reader = os.Stdin
	setupOut io.Writer = os.Stdout
)

// stdinIsTerminal reports whether stdin is a terminal, so setup can ask instead of
// guess: the terminal ioctl succeeds only on a tty (not on /dev/null, a pipe or a file).
// Tests replace it.
var stdinIsTerminal = func() bool { return isTerminal(os.Stdin.Fd()) }

// isTerminal reports whether fd is a terminal (TCGETS succeeds on it).
func isTerminal(fd uintptr) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return errno == 0
}

// setupProbe is how the interactive setup checks one found CLI: the same one-word task
// `baton doctor --probe` gives a worker. Tests replace it.
var setupProbe = probeWorker

// cmdSetup finds the known agent CLIs on PATH and writes config.toml (the file
// config.Load reads) with one worker per CLI found, named after the CLI: tier cheap
// for vibe, scarce for the others, cheap ones first, and the lead key set by
// setupLeadOrder. With no config file and a terminal on stdin it asks instead of
// guessing (cmdSetupInteractive); without a terminal it writes today's file, byte for
// byte, so scripts and leads keep working. An existing config file is never overwritten: it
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
	// No config file yet and a person at the terminal: ask instead of guessing.
	if stdinIsTerminal() {
		return cmdSetupInteractive(found, cfgDir, path)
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

// probePrefixRE matches the "probe NAME (ID): Ns: " start of a failed probe's message.
var probePrefixRE = regexp.MustCompile(`^probe \S+( \([^)]*\))?: (\d+s: )?`)

// errNoAgentCLI is the interactive setup's error when every found CLI failed its probe
// or was skipped: there is nothing to write.
var errNoAgentCLI = errors.New("no agent CLI to set up; sign in to one (or install one) and run baton setup again")

// setupPick is one worker the interactive setup writes: a kept CLI and the tier the
// user chose for its plan.
type setupPick struct {
	cli  string
	tier string
}

// cmdSetupInteractive is `baton setup` with no config file and a person at the terminal:
// it asks whether to probe the found CLIs, each kept CLI's allowance and the lead, then
// writes config.toml from the answers. found is in setup's order (cheap first); path is
// the config file to write (it does not exist yet), in cfgDir.
func cmdSetupInteractive(found []string, cfgDir, path string) error {
	r := bufio.NewReader(setupIn)
	fmt.Fprintf(setupOut, "Found these agent CLIs: %s.\n", strings.Join(found, ", "))

	kept := found
	var failed []string
	answer, ok := setupAsk(r, "Check that each one is signed in? It gives each a one-word task (a few seconds, a tiny bit of each plan). [Y/n] ")
	if !ok || answer == "" || strings.HasPrefix(strings.ToLower(answer), "y") {
		kept, failed = setupRunProbes(found)
	}
	if len(kept) == 0 {
		return errNoAgentCLI
	}

	fmt.Fprintln(setupOut, "How big is each plan's allowance? large = use it freely, small = only when a task needs it, skip = leave it out.")
	var workers []setupPick
	for _, cli := range kept {
		if tier := setupAskAllowance(r, cli); tier != "" {
			workers = append(workers, setupPick{cli, tier})
		}
	}
	if len(workers) == 0 {
		return errNoAgentCLI
	}

	names := make([]string, len(workers))
	for i, w := range workers {
		names[i] = w.cli
	}
	lead := setupAskLead(r, names)

	// Cheap first, then scarce, each in the found order: the first worker is what a
	// run without --to gets.
	var cheap, scarce []setupPick
	for _, w := range workers {
		if w.tier == "cheap" {
			cheap = append(cheap, w)
		} else {
			scarce = append(scarce, w)
		}
	}
	workers = append(cheap, scarce...)

	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(setupInteractiveConfigText(workers, lead)), 0o644); err != nil {
		return err
	}

	lines := make([]string, len(workers))
	for i, w := range workers {
		lines[i] = fmt.Sprintf("%s (%s)", w.cli, w.tier)
	}
	fmt.Fprintf(setupOut, "Wrote %s: %s; lead %s.\n", path, strings.Join(lines, ", "), lead)
	fmt.Fprintln(setupOut, "Start with: baton")
	fmt.Fprintln(setupOut, "Local models, other models or changes later: ask your lead (it follows `baton guide setup`).")
	for _, cli := range failed {
		fmt.Fprintf(setupOut, "Not added: %s (not working). Fix it, then add it to the file or ask your lead.\n", cli)
	}
	return nil
}

// setupAsk prints prompt and reads one answer line. It returns ok=false at EOF (no data
// left): the caller takes the question's default for this and every later question, so a
// closed stdin neither hangs nor fails the setup.
func setupAsk(r *bufio.Reader, prompt string) (answer string, ok bool) {
	fmt.Fprint(setupOut, prompt)
	line, err := r.ReadString('\n')
	answer = strings.TrimSpace(line)
	if err != nil && answer == "" {
		return "", false
	}
	return answer, true
}

// setupRunProbes gives every found CLI the probe task at once, one worker per CLI, and
// prints each result line as it arrives (order of completion). It returns the CLIs that
// passed and those that failed, both in found order.
func setupRunProbes(found []string) (kept, failed []string) {
	type outcome struct {
		cli string
		res probeResult
	}
	results := make(chan outcome, len(found))
	var wg sync.WaitGroup
	for _, cli := range found {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := config.Worker{Name: cli, CLI: cli, Tier: setupTier(cli), Parallel: 1}
			results <- outcome{cli, setupProbe(w)}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	passed := map[string]bool{}
	for o := range results {
		if o.res.ok {
			fmt.Fprintf(setupOut, "  %s: ok\n", o.cli)
			passed[o.cli] = true
		} else {
			// The probe's message carries the first line of the error, after a
			// "probe NAME (ID): Ns: " prefix that means nothing here.
			fmt.Fprintf(setupOut, "  %s: not working: %s\n", o.cli, probePrefixRE.ReplaceAllString(o.res.msg, ""))
		}
	}
	for _, cli := range found {
		if passed[cli] {
			kept = append(kept, cli)
		} else {
			failed = append(failed, cli)
		}
	}
	return kept, failed
}

// setupAskAllowance asks one kept CLI's plan allowance and returns its tier ("cheap" for
// large, "scarce" for small), or "" when the user skips the CLI. An empty answer (or EOF)
// takes the default — large for vibe, small for the others, shown as the capital letter.
// Anything else is asked again, at most 3 times, then the default.
func setupAskAllowance(r *bufio.Reader, cli string) string {
	def := setupTier(cli)
	hint := "l/S/skip"
	if def == "cheap" {
		hint = "L/s/skip"
	}
	for attempt := 0; attempt < 3; attempt++ {
		answer, ok := setupAsk(r, fmt.Sprintf("  %s [%s]: ", cli, hint))
		if !ok {
			return def
		}
		switch strings.ToLower(answer) {
		case "":
			return def
		case "l", "large":
			return "cheap"
		case "s", "small":
			return "scarce"
		case "skip", "n":
			return ""
		}
	}
	return def
}

// setupAskLead asks which kept CLI the user talks to (the lead). The default is
// setupLeadName(kept); an empty answer (or EOF) takes it, an unknown name is asked again,
// at most 3 times, then the default. With only one kept CLI there is nothing to ask.
func setupAskLead(r *bufio.Reader, kept []string) string {
	if len(kept) == 1 {
		return kept[0]
	}
	def := setupLeadName(kept)
	for attempt := 0; attempt < 3; attempt++ {
		answer, ok := setupAsk(r, fmt.Sprintf("Which one do you talk to (the lead)? %s [%s]: ", strings.Join(kept, ", "), def))
		if !ok || answer == "" {
			return def
		}
		for _, cli := range kept {
			if strings.EqualFold(answer, cli) {
				return cli
			}
		}
	}
	return def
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

// setupConfigHeader writes the config file's comment block explaining the worker keys,
// up to its last sentence: each setup path words that sentence its own way and writes it
// right after, on the same line.
func setupConfigHeader(b *strings.Builder) {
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
	b.WriteString("# is free. ")
}

// setupConfigText is the config file the non-interactive `baton setup` writes: the header
// and its last sentence, the lead key, then one [[worker]] entry per CLI found.
func setupConfigText(clis []string) string {
	var b strings.Builder
	setupConfigHeader(&b)
	b.WriteString("This file was written by `baton setup`: one worker per CLI found on\n# PATH, tier cheap for vibe and scarce for the others, parallel 2.\n")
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

// setupInteractiveConfigText is the config file the interactive setup writes: the same
// header, with its last sentence saying the tiers came from the user's answers, the
// chosen lead, then the kept workers (cheap first, then scarce, each in the found order).
func setupInteractiveConfigText(workers []setupPick, lead string) string {
	var b strings.Builder
	setupConfigHeader(&b)
	b.WriteString("This file was written by `baton setup` from your answers: one worker per CLI you kept, the tiers you chose, parallel 2.\n")
	b.WriteString("\n")
	fmt.Fprintf(&b, "lead = %q\n\n", lead)
	for i, w := range workers {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[[worker]]\nname = %q\ncli = %q\ntier = %q\nparallel = %d\n", w.cli, w.cli, w.tier, setupParallel)
	}
	return b.String()
}
