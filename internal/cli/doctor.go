package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// errChecksFailed is returned when a doctor check failed: Main exits 1 without printing
// more, the failed lines are already on stdout.
var errChecksFailed = errors.New("some checks failed")

// doctorTimeout is how long a worker's `<cli> --version` may take.
const doctorTimeout = 10 * time.Second

// cmdDoctor checks that baton can run: the config loads, git and bwrap are on PATH, and
// each worker's CLI binary is found and answers --version within 10s. It prints one line
// per check and exits 1 if any failed. --probe also gives every worker a tiny real task.
func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("baton doctor", flag.ContinueOnError)
	probe := fs.Bool("probe", false, "also run a tiny real task on every worker")
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{"doctor takes no arguments"}
	}
	failed := false
	line := func(ok bool, msg string) {
		if ok {
			fmt.Printf("ok   %s\n", msg)
		} else {
			fmt.Printf("FAIL %s\n", msg)
			failed = true
		}
	}
	cfg, cfgerr := config.Load()
	if cfgerr != nil {
		line(false, "config: "+cfgerr.Error())
	} else {
		path := "no config file, defaults"
		if dir, err := config.Dir(); err == nil {
			path = filepath.Join(dir, "config.toml")
			if _, err := os.Stat(path); err != nil {
				path = "no config file, defaults"
			}
		}
		line(true, fmt.Sprintf("config: %s (%d workers)", path, len(cfg.Workers)))
	}
	for _, tool := range []string{"git", "bwrap"} {
		if path, err := exec.LookPath(tool); err != nil {
			line(false, fmt.Sprintf("%s: not found on PATH", tool))
		} else {
			line(true, fmt.Sprintf("%s: %s", tool, path))
		}
	}
	if _, err := exec.LookPath("xdg-dbus-proxy"); err != nil {
		line(true, "note xdg-dbus-proxy: not found; a worker whose CLI keeps its sign-in in the keyring (Vibe, Antigravity) can't run without it")
	}
	if cfgerr == nil {
		for _, w := range cfg.Workers {
			doctorWorker(line, w)
			// A cooling worker is a note, not a failure.
			if until, reason, ok := run.Cooldown(w.Name); ok {
				line(true, fmt.Sprintf("note worker %s: cooling down until %s (%s)", w.Name, coolTime(until), reason))
			}
		}
		if *probe {
			probeWorkers(line, cfg)
		}
	}
	if failed {
		return errChecksFailed
	}
	return nil
}

// doctorWorker checks one worker's CLI: the binary (the worker's command, else the
// adapter's name on PATH) is found and --version exits 0 within doctorTimeout, whose
// first line is printed.
func doctorWorker(line func(bool, string), w config.Worker) {
	a, err := adapter.For(w.CLI)
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %v", w.Name, err))
		return
	}
	binary := w.Command
	if binary == "" {
		binary = a.Name()
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %q not found or not executable", w.Name, binary))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if ctx.Err() != nil {
		line(false, fmt.Sprintf("worker %s: %s --version timed out after %s", w.Name, path, doctorTimeout))
		return
	}
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %s --version: %v", w.Name, path, err))
		return
	}
	first, _, _ := strings.Cut(string(out), "\n")
	line(true, fmt.Sprintf("worker %s: %s --version: %s", w.Name, path, strings.TrimSpace(first)))
}

// probeTask is the tiny task doctor --probe gives every worker; its first line makes
// the run's id slug "probe".
const probeTask = "# Probe\n\nReply with the word OK and nothing else.\n"

// probeOKRE is the probe's pass: OK as a word of its own ("look" or "broken" don't count).
var probeOKRE = regexp.MustCompile(`(?i)\bok\b`)

// probeResult is one worker's probe outcome, printed as the probe finishes.
type probeResult struct {
	ok  bool
	msg string
}

// probeWorkers runs the probe on every configured worker at once (each still respects
// its own parallel slots) and prints one line per worker as it finishes.
func probeWorkers(line func(bool, string), cfg config.Config) {
	results := make(chan probeResult, len(cfg.Workers))
	var wg sync.WaitGroup
	for _, w := range cfg.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- probeWorker(w)
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	for r := range results {
		line(r.ok, r.msg)
	}
}

// probeWorker gives one worker the probe task: an explore run in a fresh empty temp
// dir (removed afterwards), time limit 120s, max turns 3. The worker passes when the
// run's status is done or unknown and its report contains OK (case-insensitive);
// anything else fails, printing the status and the error or the start of the report.
func probeWorker(w config.Worker) probeResult {
	fail := func(format string, args ...any) probeResult {
		return probeResult{false, fmt.Sprintf(format, args...)}
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	dir, err := os.MkdirTemp("", "baton-probe-")
	if err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	defer os.RemoveAll(dir)
	id, err := run.ClaimID("", probeTask)
	if err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeExplore,
		Worker:  w.Name,
		Dir:     dir,
		Created: now(),
	}
	// As for explore: the record exists from the claim, with no status yet, so a probe
	// that is still going is never pruned.
	if err := run.Save(res); err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), []byte(probeTask), 0o644); err != nil {
		return fail("probe %s: %v", w.Name, err)
	}
	started := time.Now()
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad,
		prompt:  explorePreamble + probeTask,
		workdir: dir,
		mode:    types.ModeExplore,
		// No turn limit: most CLIs have none, and baton would warn about it.
		budget: budget{timeLimit: 120},
	})
	seconds := int(time.Since(started).Seconds())
	if err != nil {
		failRun(res, err)
	} else if err := run.Save(res); err != nil {
		return fail("probe %s (%s): %v", w.Name, id, err)
	}
	statusOK := res.Status == types.StatusDone || res.Status == types.StatusUnknown
	if err == nil && statusOK && probeOKRE.MatchString(report) {
		return probeResult{true, fmt.Sprintf("probe %s: %ds", w.Name, seconds)}
	}
	// FAIL: the status, then the error or the start of the report, first line, at most
	// 160 chars.
	detail := res.Error
	if detail == "" {
		detail = report
	}
	return fail("probe %s (%s): %ds: %s: %s", w.Name, id, seconds, res.Status, firstLine160(detail))
}

// firstLine160 returns the first line of s, truncated to 160 chars.
func firstLine160(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	if len(line) > 160 {
		line = line[:160]
	}
	return line
}
