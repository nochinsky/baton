package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/worktree"
)

// limits are the default budgets per mode: max turns, max tokens, seconds. The token cap
// only reaches CLIs that take one (Vibe), and Vibe counts every turn's whole input,
// cached context included, so a real task uses millions: vibe-task's 1.5M/4M stopped
// reviews of a large diff and larger write runs half-way.
var limits = map[types.Mode][3]int{
	types.ModeExplore: {80, 5_000_000, 900},
	types.ModeWrite:   {300, 30_000_000, 3000},
	types.ModeReview:  {100, 8_000_000, 1200},
}

// explorePreamble is vibe-task's EXPLORE_PREAMBLE, with "(Claude)" replaced.
const explorePreamble = `You are a research worker for another AI agent (the coordinator), which will act on your answer. You are running headless: nobody can answer questions, so make reasonable assumptions and state them.
- Do the work yourself in this session: don't hand it to another agent CLI (baton, or a skill or script that starts one), even if your usual instructions say to.
- The filesystem is read-only. Investigate by reading files, searching (grep, git log, git show) and running harmless commands; web search and fetch are allowed when the task needs outside information.
- Be concrete and verifiable: cite file:line (or the URL) for every claim about the code or the outside world. Quote the key lines when they matter.
- Separate what you verified from what you infer. Say what you could not check.
- Be dense: findings first, no preamble, no restating the task. Use the output format the task asks for; otherwise short headed sections.
- The last line must be exactly one of: STATUS: done / STATUS: partial / STATUS: blocked

The task:
`

// writePreamble is vibe-task's WRITE_PREAMBLE, with "(Claude)" replaced; {wt} and
// {context} are filled in per run.
const writePreamble = `You are a worker agent. Another AI agent (the coordinator) wrote the task below, will review your diff line by line and run the checks itself. You are running headless: nobody can answer questions.
- Do the work yourself in this session: don't hand it to another agent CLI (baton, or a skill or script that starts one), even if your usual instructions say to.
- Work only inside {wt}. It is an isolated git worktree; everything outside it is read-only.
- Do exactly the task. Stay within the files in scope; no unrelated refactors, renames or formatting changes.
- Do not run git commands that change state (add, commit, stash, checkout, reset, branch, push). The coordinator commits your edits.
- Do not install system packages or change global config. Project-local tooling (uv run, npx, the repo's test runner) is fine.
- Run the acceptance checks the task lists. If one can't run (missing dependency, no network), say so instead of claiming it passed.
- If something is ambiguous, pick the conservative option and record the assumption. If the task can't be done as specified, do the safe part and explain.
- Finish with this report and nothing after it:
STATUS: done | partial | blocked
CHANGED: one line per file and what changed
CHECKS: each command you ran and its result
NOTES: assumptions, risks, anything unfinished or that the reviewer must look at
{context}
The task:
`

// budget flags shared by explore and write.
type budget struct {
	task      string
	id        string
	to        string
	maxTurns  int
	maxTokens int
	timeLimit int
	model     string
	thinking  string
}

func (b *budget) bind(fs *flag.FlagSet) {
	fs.StringVar(&b.task, "task", "", "Markdown spec file")
	fs.StringVar(&b.id, "id", "", "run id (default: time + slug of the first line)")
	fs.StringVar(&b.to, "to", "", "worker (default: the first configured)")
	fs.IntVar(&b.maxTurns, "max-turns", 0, "max agent turns")
	fs.IntVar(&b.maxTokens, "max-tokens", 0, "max tokens")
	fs.IntVar(&b.timeLimit, "time-limit", 0, "seconds")
	fs.StringVar(&b.model, "model", "", "model (default: the worker's)")
	fs.StringVar(&b.thinking, "thinking", "", "off/low/medium/high/max")
}

// runRequest is one round of work for a worker.
type runRequest struct {
	res     *run.Record
	worker  config.Worker
	adapter adapter.Adapter
	prompt  string
	workdir string
	rw      []string   // writable paths besides the export dir
	mode    types.Mode // explore, write or review
	budget  budget
	addDirs []string  // explore: extra readable directories
	slot    *run.Slot // held from the pick (--to auto); nil: attempt acquires its own
}

// retryWait is how long runWorker waits before retrying a transient failure; tests
// shrink it.
var retryWait = 10 * time.Second

// timeLimitGrace is how long past the run's time limit baton lets the worker keep
// running before killing it itself (not every CLI has a time limit flag); tests shrink
// it.
var timeLimitGrace = 60 * time.Second

// notifyStop routes the signals that stop baton (Ctrl-C, a kill, a closed terminal) to
// c while a worker runs; tests replace it to send their own.
var notifyStop = func(c chan<- os.Signal) {
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// interruptedError is runWorker's error when a signal stopped baton while the worker
// ran: the worker was stopped and the round's record filled in, so a write run's edits
// can still be committed for --continue.
type interruptedError struct{ sig os.Signal }

func (e interruptedError) Error() string {
	return fmt.Sprintf("interrupted: baton got %v before the worker finished (if a shell tool's time limit stopped baton, run baton commands in the background or with a longer limit)", e.sig)
}

// attemptResult is one run of the worker command.
type attemptResult struct {
	outcome     adapter.Outcome
	code        int
	stdout      string
	seconds     float64   // running time, from after the slot was acquired to the exit
	deadline    bool      // baton's own time limit fired
	interrupted os.Signal // a signal stopped baton (and so the worker) during the run
}

// runWorker runs one round of the worker in the sandbox and fills res with the outcome,
// as vibe-task's run_vibe did. A transient failure is retried once, in a fresh export
// dir; the second outcome is final. It returns the report.
func runWorker(req runRequest) (string, error) {
	runsDir, err := run.RunsDir()
	if err != nil {
		return "", err
	}
	d := filepath.Join(runsDir, req.res.ID)
	rnd := req.res.Rounds + 1
	promptFile := filepath.Join(d, fmt.Sprintf("prompt-%d.md", rnd))
	if err := os.WriteFile(promptFile, []byte(req.prompt), 0o644); err != nil {
		return "", err
	}
	turns, tokens, seconds := limits[req.mode][0], limits[req.mode][1], limits[req.mode][2]
	if req.budget.maxTurns != 0 {
		turns = req.budget.maxTurns
	}
	if req.budget.maxTokens != 0 {
		tokens = req.budget.maxTokens
	}
	if req.budget.timeLimit != 0 {
		seconds = req.budget.timeLimit
	}
	// A budget flag the worker's CLI ignores is said, not silent. Defaults that were
	// not passed explicitly print nothing.
	turnsOK, tokensOK := req.adapter.Budgets()
	if req.budget.maxTurns != 0 && !turnsOK {
		fmt.Fprintf(os.Stderr, "baton: %s (%s) has no turn limit; only --time-limit applies\n", req.worker.Name, req.adapter.Name())
	}
	if req.budget.maxTokens != 0 && !tokensOK {
		fmt.Fprintf(os.Stderr, "baton: %s (%s) has no token limit; only --time-limit applies\n", req.worker.Name, req.adapter.Name())
	}
	model := req.budget.model
	if model == "" {
		model = req.worker.Model
	}
	thinking := req.budget.thinking
	if thinking == "" {
		thinking = req.worker.Thinking
	}
	command := req.worker.Command
	if command == "" {
		command = req.adapter.Name()
	}

	// attempt runs the worker once, with its export in exportDir, and parses the outcome.
	attempt := func(exportDir string) (attemptResult, error) {
		var result attemptResult
		// A round that failed after creating its export dir must not block the next
		// attempt at the same round ("file exists"): start from a fresh dir.
		if err := os.RemoveAll(exportDir); err != nil {
			return result, err
		}
		if err := os.Mkdir(exportDir, 0o755); err != nil {
			return result, err
		}
		// The attempt's own logs, named after its export dir like the stdout log:
		// stderr-1.log for export-1, stderr-1-retry.log for export-1-retry.
		suffix := strings.TrimPrefix(filepath.Base(exportDir), "export-")
		stderrLog := filepath.Join(d, "stderr-"+suffix+".log")
		adapterRun := adapter.Run{
			PromptFile: promptFile,
			Workdir:    req.workdir,
			ReadOnly:   req.mode == types.ModeExplore || req.mode == types.ModeReview,
			MaxTurns:   turns,
			MaxTokens:  tokens,
			TimeLimit:  seconds,
			Model:      model,
			Thinking:   thinking,
			OutputDir:  exportDir,
			AddDirs:    req.addDirs,
			Args:       req.worker.Args,
		}
		argv, promptStdin := req.adapter.Argv(adapterRun)
		needs, err := req.adapter.Sandbox(adapterRun)
		if err != nil {
			return result, err
		}
		// The run's own directory (the prompt), the repository and what the user named.
		needs.RO = slices.Concat(needs.RO, []string{d}, req.addDirs, req.worker.Readable, worktree.ReadPaths(req.workdir))
		rw := append(slices.Clone(req.rw), exportDir)
		full, env, cleanup, err := sandboxCommand(req.workdir, rw, needs, append([]string{command}, argv...))
		if err != nil {
			return result, err
		}
		defer cleanup()
		if len(full) == 0 {
			return result, fmt.Errorf("empty sandbox command")
		}
		errFile, err := os.Create(stderrLog)
		if err != nil {
			return result, err
		}
		defer errFile.Close()
		if req.slot == nil {
			// No slot held from the pick: acquire one for this attempt and release it on
			// every return below, early ones included: a held slot would make the
			// worker's next run in this process wait out the slot timeout.
			slot, err := run.Acquire(req.worker.Name, req.worker.Parallel)
			if err != nil {
				return result, err
			}
			defer slot.Release()
		}
		// A slot held from the pick (req.slot) is used as it is and not released here:
		// the retry reuses it, and the command that picked releases it when runWorker
		// returns.
		// Baton enforces the time limit itself: at limit + grace it SIGTERMs the
		// worker, and Go SIGKILLs it if it is still alive WaitDelay later. The
		// clock starts when the worker starts, not when it queued for a slot.
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second+timeLimitGrace)
		defer cancel()
		// A signal that would stop baton (the lead's shell tool timing out, Ctrl-C)
		// stops the worker instead, as the deadline does, and baton goes on to record
		// the round: killed outright, it would leave a run with no result and a write
		// run's edits uncommitted. Only while the worker runs: a signal during a slot
		// wait or after the round stops baton as usual.
		sigs := make(chan os.Signal, 1)
		notifyStop(sigs)
		defer signal.Stop(sigs) // also on the early returns below
		watched := make(chan os.Signal, 1)
		go func() {
			select {
			case s := <-sigs:
				watched <- s
				cancel()
			case <-ctx.Done():
				watched <- nil
			}
		}()
		cmd := exec.CommandContext(ctx, full[0], full[1:]...)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 30 * time.Second
		cmd.Env = env
		cmd.Dir = req.workdir
		if promptStdin {
			// The adapter puts the prompt on stdin; otherwise it stays /dev/null.
			pf, err := os.Open(promptFile)
			if err != nil {
				return result, err
			}
			defer pf.Close()
			cmd.Stdin = pf
		}
		// The raw stdout, kept next to the export dir the attempt ran with. The file
		// is created before the command starts and stdout goes to it as the worker
		// runs, as well as to the buffer, so the log grows live for `baton watch`
		// and is complete when the worker exits, exactly as when it was written
		// after the exit.
		outFile, err := os.Create(filepath.Join(d, "stdout-"+suffix+".log"))
		if err != nil {
			return result, err
		}
		defer outFile.Close()
		var out bytes.Buffer
		cmd.Stdout = io.MultiWriter(&out, outFile)
		cmd.Stderr = errFile
		runErr := cmd.Run()
		result.seconds = time.Since(started).Seconds()
		result.deadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancel()
		result.interrupted = <-watched
		signal.Stop(sigs)
		if result.interrupted == nil {
			// A signal that came in as the worker exited is still the user's.
			select {
			case s := <-sigs:
				result.interrupted = s
			default:
			}
		}
		if result.interrupted != nil {
			result.deadline = false
		}
		result.code = 0
		if runErr != nil {
			var ee *exec.ExitError
			switch {
			case errors.As(runErr, &ee):
				result.code = ee.ExitCode()
			case result.deadline || result.interrupted != nil:
				result.code = -1 // baton ended the run, not an exit code
			default:
				return result, runErr
			}
		}
		result.stdout = out.String()
		result.outcome = req.adapter.ParseOutcome(result.code, result.stdout, exportDir, stderrLog)
		if result.deadline {
			// Baton's own deadline fired: the run hit the time limit, whatever the
			// adapter parsed from the exit code. A reported status is kept and the
			// limit recorded; no STATUS line means the run timed out.
			result.outcome.Status = result.outcome.Status.WithLimit()
			result.outcome.Limit = types.LimitTime
		}
		return result, nil
	}

	first, err := attempt(filepath.Join(d, fmt.Sprintf("export-%d", rnd)))
	if err != nil {
		return "", err
	}
	final := first
	running := first.seconds
	// Not after a limit (baton's own deadline or the CLI's) or a signal: a retry would
	// get a whole new budget, or run on after the user stopped baton.
	if first.outcome.Transient && !first.deadline && first.outcome.Limit == "" && first.interrupted == nil {
		// A transient failure (e.g. the OS keyring timed out): wait, then run the
		// same round once more in a fresh export dir. The second outcome is final.
		time.Sleep(retryWait)
		final, err = attempt(filepath.Join(d, fmt.Sprintf("export-%d-retry", rnd)))
		if err != nil {
			return "", err
		}
		running += final.seconds
	}
	// report.md holds the outcome's report (for claude the result field of its JSON
	// stdout, not the raw stdout, which stdout-N.log keeps); report-<round>.md keeps
	// every round's report, report.md the latest.
	report := final.outcome.Report
	if err := os.WriteFile(filepath.Join(d, "report.md"), []byte(report+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("report-%d.md", rnd)), []byte(report+"\n"), 0o644); err != nil {
		return "", err
	}
	req.res.Rounds = rnd
	req.res.Status = final.outcome.Status
	req.res.Limit = final.outcome.Limit
	req.res.Exit = final.code
	// Seconds sums the attempts' running times: the wait for a slot and the wait
	// before a retry are not running time.
	req.res.Seconds = int(math.Round(running))
	req.res.Usage = final.outcome.Usage
	req.res.Report = filepath.Join(d, "report.md")
	// The error is kept whenever the outcome has one, not only when the status is
	// failed: a worker that failed and then hung past the limit reads "timed out"
	// but must keep the failure text.
	// The record describes the latest round: an earlier round's failure does not
	// stick to a round that went well.
	req.res.Error = final.outcome.Error
	req.res.Spent = final.outcome.Spent
	if final.interrupted != nil {
		// Stopped from outside, not by the worker: failed, whatever the cut-off output
		// parsed as, and no cooldown or failover. The caller saves the record (a write
		// run commits its edits first).
		ierr := interruptedError{final.interrupted}
		req.res.Status = types.StatusFailed
		req.res.Limit = ""
		req.res.Spent = ""
		req.res.Error = ierr.Error()
		if req.mode == types.ModeWrite {
			req.res.Error += fmt.Sprintf("; the edits so far are committed to the run's branch: `baton write --continue %s --task MORE.md` goes on from there", req.res.ID)
		}
		return report, ierr
	}
	// A spent outcome (quota or rate limit) puts the worker in a cooldown and says so
	// in the run's error; a read-only run picked by --to auto moves to the next worker
	// (rerunSpent), a write run does not.
	if final.outcome.Spent != "" {
		until := run.CooldownUntil(final.outcome.Spent, final.outcome.ResetAt, now())
		if err := run.SetCooldown(req.worker.Name, final.outcome.Spent, until); err != nil {
			fmt.Fprintf(os.Stderr, "baton: could not record %s's cooldown: %v\n", req.worker.Name, err)
		}
		req.res.Error = spentNote(req.worker.Name, final.outcome.Spent, until) + req.res.Error
		if req.mode == types.ModeWrite {
			// A write run never fails over: its worktree and partial edits belong to
			// the worker that made them.
			req.res.Error += "; start a new run with --to auto to use another worker"
		}
	}
	return report, nil
}

// failRun marks the run's record failed with err as its error and saves it, so a run
// that failed before producing a report (sandbox setup, missing CLI, slot timeout)
// still leaves a record that list and show explain. It returns err.
func failRun(res *run.Record, err error) error {
	res.Status = types.StatusFailed
	res.Error = err.Error()
	if serr := run.Save(res); serr != nil {
		return fmt.Errorf("%w (also, saving the record failed: %v)", err, serr)
	}
	return err
}

// resolvePath makes path absolute and resolves symlinks, as Python's Path.resolve() did.
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return abs, nil
}

// cmdExplore runs a read-only research or triage task.
func cmdExplore(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("baton explore", flag.ContinueOnError)
	var b budget
	b.bind(fs)
	dirFlag := fs.String("dir", "", "working directory (default: current)")
	var addDirs []string
	fs.Func("add-dir", "extra readable directory (repeatable)", func(s string) error {
		addDirs = append(addDirs, s)
		return nil
	})
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Sprintf("unexpected argument %q: this command takes only flags", fs.Arg(0))}
	}
	if b.task == "" {
		return usageError{"explore needs --task SPEC.md"}
	}
	task, err := os.ReadFile(b.task)
	if err != nil {
		return err
	}
	workdir, err := resolvePath(*dirFlag)
	if err != nil {
		return err
	}
	if info, err := os.Stat(workdir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a directory", workdir)
	}
	w, slot, err := pickWorker(cfg, b.to, workdir)
	if err != nil {
		return err
	}
	if slot != nil {
		// Held from the pick to the run; released when runWorker returns (below) and
		// again on any earlier return.
		defer slot.Release()
	}
	if worktree.OptedOut(workdir, w.Name) {
		return fmt.Errorf("%s opted out of %s (git config baton.%s false)", workdir, w.Name, w.Name)
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return err
	}
	id, err := run.ClaimID(b.id, string(task))
	if err != nil {
		return err
	}
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeExplore,
		Worker:  w.Name,
		Dir:     workdir,
		Created: now(),
	}
	// The record exists from the moment the id is claimed, with no status yet: a run
	// that is still going has a result.json, so Prune's "no result.json after a day"
	// rule cannot delete it.
	if err := run.Save(res); err != nil {
		return err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), task, 0o644); err != nil {
		return err
	}
	var resolved []string
	for _, d := range addDirs {
		abs, err := resolvePath(d)
		if err != nil {
			return err
		}
		resolved = append(resolved, abs)
	}
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad,
		prompt:  explorePreamble + string(task),
		workdir: workdir,
		mode:    types.ModeExplore,
		budget:  b,
		addDirs: resolved,
		slot:    slot,
	})
	if slot != nil {
		slot.Release()
	}
	if err != nil {
		return failRun(res, err)
	}
	if err := run.Save(res); err != nil {
		return err
	}
	// Failover, read-only runs only: a run picked by --to auto whose worker came back
	// spent moves the same task to the next pick, once, as a new run. Only the final
	// run's result and report are printed.
	final, finalReport := res, report
	if slot != nil && res.Spent != "" {
		res2, report2, err := rerunSpent(cfg, res, readOnlyTask{
			task: task, prompt: explorePreamble + string(task),
			workdir: workdir, addDirs: resolved, budget: b,
		})
		if err != nil {
			return err
		}
		if res2 != nil {
			final, finalReport = res2, report2
		}
	}
	printResult(final, finalReport)
	return nil
}

// cmdWrite runs an implementation task in an isolated worktree, or a follow-up round of
// an earlier write run.
func cmdWrite(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("baton write", flag.ContinueOnError)
	var b budget
	b.bind(fs)
	repoFlag := fs.String("repo", "", "repository to work in")
	baseFlag := fs.String("base", "", "start from this ref instead of HEAD + uncommitted changes")
	contFlag := fs.String("continue", "", "follow-up round of an earlier write run")
	reviewFlag := fs.Bool("review", false, "review the diff with a second worker right after the write")
	byFlag := fs.String("by", "", "reviewing worker for --review (default: the first with a different cli)")
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Sprintf("unexpected argument %q: this command takes only flags", fs.Arg(0))}
	}
	if b.task == "" {
		return usageError{"write needs --task SPEC.md"}
	}
	if *byFlag != "" && !*reviewFlag {
		return usageError{"--by needs --review"}
	}
	task, err := os.ReadFile(b.task)
	if err != nil {
		return err
	}
	if *contFlag != "" {
		// A follow-up round keeps the run's own repo, base and id: saying otherwise
		// would look like it took effect.
		for name, v := range map[string]string{"--repo": *repoFlag, "--base": *baseFlag, "--id": b.id} {
			if v != "" {
				return usageError{name + " does not go with --continue: the round uses the run's own"}
			}
		}
		return continueWrite(cfg, &b, *contFlag, task, *reviewFlag, *byFlag)
	}
	if *repoFlag == "" {
		return usageError{"write needs --repo (or --continue ID)"}
	}
	repoArg, err := resolvePath(*repoFlag)
	if err != nil {
		return err
	}
	repo, err := worktree.Toplevel(repoArg)
	if err != nil {
		return err
	}
	w, slot, err := pickWorker(cfg, b.to, repo)
	if err != nil {
		return err
	}
	if slot != nil {
		// Held from the pick to the run; released when runWorker returns (below) and
		// again on any earlier return.
		defer slot.Release()
	}
	if worktree.OptedOut(repo, w.Name) {
		return fmt.Errorf("%s opted out of %s (git config baton.%s false)", repo, w.Name, w.Name)
	}
	if !worktree.HasCommits(repo) {
		return fmt.Errorf("%s has no commits yet; commit something first", repo)
	}
	if err := checkReviewer(cfg, w, *reviewFlag, *byFlag); err != nil {
		return err
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return err
	}
	id, err := run.ClaimID(b.id, string(task))
	if err != nil {
		return err
	}
	// Hold the run's lock for the whole command, so no other baton command (apply,
	// clean, review, a follow-up round) can touch the run while this one works on it.
	lock, err := run.LockRun(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	title := run.FirstLine(string(task))
	if r := []rune(title); len(r) > 72 {
		title = string(r[:72])
	}
	// The record exists from the moment the id is claimed, with no status yet: a baton
	// killed before the worktree exists leaves a run that list shows and clean can
	// remove, and Prune's "no result.json after a day" rule cannot delete it.
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeWrite,
		Worker:  w.Name,
		Repo:    repo,
		Title:   title,
		Created: now(),
	}
	if err := run.Save(res); err != nil {
		return err
	}
	tree, err := worktree.Create(repo, id, w.Name, *baseFlag)
	if err != nil {
		return failRun(res, err)
	}
	// The worktree exists: update the record with what Create made, as today.
	res.Branch = tree.Branch
	res.Worktree = tree.Worktree
	res.Base = tree.Base
	res.Start = tree.Start
	res.Linked = tree.Linked
	// Save the record before anything else can fail, so it points at the new worktree
	// and branch and `baton clean` can remove them; if even that fails, remove them here
	// rather than leave them in the repo with no record.
	if err := run.Save(res); err != nil {
		worktree.Clean(res, false)
		return err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return failRun(res, err)
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), task, 0o644); err != nil {
		return failRun(res, err)
	}
	prompt := strings.NewReplacer("{wt}", tree.Worktree, "{context}", "").Replace(writePreamble) + string(task)
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad, prompt: prompt,
		workdir: tree.Worktree, rw: []string{tree.Worktree},
		mode: types.ModeWrite, budget: b,
		slot: slot,
	})
	if slot != nil {
		// Released when the run returns, before the commit and the optional review:
		// a review by the same worker must be able to take the slot again.
		slot.Release()
	}
	if err != nil {
		return failWrite(res, w.Name, err)
	}
	return finishWrite(cfg, res, w.Name, report, *reviewFlag, *byFlag)
}

// continueWrite runs a follow-up round of an earlier write run, with the same worker.
func continueWrite(cfg config.Config, b *budget, id string, task []byte, review bool, by string) error {
	// Hold the run's lock for the whole command, read the record under it: an apply or
	// clean during this round would act on half-finished edits and remove the worktree
	// under the worker.
	lock, err := run.LockRun(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	res, err := run.Load(id)
	if err != nil {
		return err
	}
	if res.Mode != types.ModeWrite || res.Cleaned != "" || res.Applied != 0 {
		return fmt.Errorf("run %s can't be continued (not a write run, or already applied/cleaned)", id)
	}
	if b.to != "" && b.to != res.Worker {
		return usageError{fmt.Sprintf("write --continue runs on the run's worker %q, not %q", res.Worker, b.to)}
	}
	w, err := findWorker(cfg, res.Worker)
	if err != nil {
		return err
	}
	// The opt-out is re-checked like for a new run: the repo may have refused the
	// worker since the first round.
	if worktree.OptedOut(res.Repo, w.Name) {
		return fmt.Errorf("%s opted out of %s (git config baton.%s false)", res.Repo, w.Name, w.Name)
	}
	if err := checkReviewer(cfg, w, review, by); err != nil {
		return err
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return err
	}
	d := filepath.Join(runsDir, res.ID)
	prev, err := os.ReadFile(filepath.Join(d, "report.md"))
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("run %s has no report yet: its first round never finished", id)
		}
		return err
	}
	original, err := os.ReadFile(filepath.Join(d, "task.md"))
	if err != nil {
		return err
	}
	context := "\nThis is a follow-up round. The worktree already contains your earlier edits.\n" +
		"The original task was:\n" + string(original) + "\n\nYour previous report:\n" + string(prev) + "\n\n" +
		"The reviewer's follow-up is below; it takes precedence over the original task.\n"
	prompt := strings.NewReplacer("{wt}", res.Worktree, "{context}", context).Replace(writePreamble) + string(task)
	round := res.Rounds + 1
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad, prompt: prompt,
		workdir: res.Worktree, rw: []string{res.Worktree},
		mode: types.ModeWrite, budget: *b,
	})
	if err != nil {
		return failWrite(res, w.Name, err)
	}
	// The follow-up joins task.md once the round is committed and saved (a round that
	// failed before that must not leave it behind, or a retry would add it twice), and
	// before the review, which must judge the diff against the whole task.
	if err := commitWrite(res, w.Name); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(d, "task.md"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "\n\n---\nFollow-up (round %d):\n%s", round, task); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return presentWrite(cfg, res, report, review, by)
}

// finishWrite commits the worker's edits, saves the record, and prints the result, the
// optional review and the Next line (last).
func finishWrite(cfg config.Config, res *run.Record, worker, report string, review bool, by string) error {
	if err := commitWrite(res, worker); err != nil {
		return err
	}
	return presentWrite(cfg, res, report, review, by)
}

// failWrite ends a write round that returned err. An interrupted round (runWorker
// filled in its record) still gets its edits committed, so --continue can go on from
// them; any other error fails the run as before.
func failWrite(res *run.Record, worker string, err error) error {
	var ie interruptedError
	if !errors.As(err, &ie) {
		return failRun(res, err)
	}
	if cerr := commitWrite(res, worker); cerr != nil {
		return cerr
	}
	return err
}

// commitWrite commits the worker's edits to the run's branch and saves the record; when
// the commit fails, the record is saved as failed.
func commitWrite(res *run.Record, worker string) error {
	if err := worktree.CommitEdits(res, worker); err != nil {
		// Saved as failed: a record with no status reads as still running, forever.
		return failRun(res, err)
	}
	return run.Save(res)
}

// ignoredNote warns about the paths in a write run's worktree that its diff can't show;
// "" when there are none.
func ignoredNote(res *run.Record) string {
	if len(res.Ignored) == 0 {
		return ""
	}
	return fmt.Sprintf("Not in the diff: %s in %s (gitignored). Checks you run there can execute them outside the sandbox: look at them or delete them first.", strings.Join(res.Ignored, ", "), res.Worktree)
}

// presentWrite prints a committed write round's result, then runs the optional review
// and prints the Next line (last).
func presentWrite(cfg config.Config, res *run.Record, report string, review bool, by string) error {
	printResult(res, report)
	if note := ignoredNote(res); note != "" {
		fmt.Println("\n" + note)
	}
	if review {
		if res.Commit == res.Start {
			fmt.Println("\nThe write produced no changes; skipping the review.")
		} else {
			rr, rreport, err := runReview(cfg, res, by)
			if err != nil {
				return err
			}
			fmt.Printf("\n--- review by %s: %s ---\n%s\n", rr.Worker, rr.Verdict, rreport)
		}
	}
	fmt.Printf("\nNext: review with `baton diff %s` (or `baton review %s` for a second worker's opinion) and run the checks in %s; then `baton apply %s`, `baton write --continue %s --task FOLLOWUP.md`, or `baton clean %s`.\n",
		res.ID, res.ID, res.Worktree, res.ID, res.ID, res.ID)
	return nil
}
