package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/worktree"
)

// cmdShow prints a run's result, report and diffstat.
func cmdShow(args []string) error {
	fs := flag.NewFlagSet("baton show", flag.ContinueOnError)
	id, err := parseID(fs, args)
	if err != nil {
		return err
	}
	res, err := run.Load(id)
	if err != nil {
		return err
	}
	if res.Status == "" {
		// The initial record saved at claim time has no status and no report yet:
		// the run is still going, or its baton died before saving one.
		v := *res
		v.Status = noStatus(res.ID)
		printRecord(&v)
		if v.Status == types.StatusRunning {
			fmt.Printf("\nrun %s is still running; no report yet\n", res.ID)
		} else {
			fmt.Printf("\nrun %s was interrupted: its baton stopped before the run finished\n", res.ID)
		}
		return nil
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(runsDir, res.ID, "report.md"))
	if err != nil {
		return fmt.Errorf("run %s has no report yet", res.ID)
	}
	printResult(res, strings.TrimSpace(string(data)))
	if len(res.Reviews) > 0 {
		fmt.Println("\nReviews:")
		for _, r := range res.Reviews {
			fmt.Printf("  %s by %s: %s\n", r.ID, r.By, r.Verdict)
		}
	}
	return nil
}

// cmdDiff prints a write run's full diff.
func cmdDiff(args []string) error {
	fs := flag.NewFlagSet("baton diff", flag.ContinueOnError)
	id, err := parseID(fs, args)
	if err != nil {
		return err
	}
	res, err := run.Load(id)
	if err != nil {
		return err
	}
	if res.Mode != types.ModeWrite {
		return fmt.Errorf("only write runs have a diff")
	}
	if res.Worktree == "" {
		return fmt.Errorf("run %s never got a worktree: it failed before (see `baton show %s`)", res.ID, res.ID)
	}
	if res.Cleaned != "" {
		return fmt.Errorf("run %s was cleaned; only a write run whose worktree still exists has a diff", res.ID)
	}
	out, err := worktree.Diff(res)
	if err != nil {
		return err
	}
	if _, err = os.Stdout.Write(out); err != nil {
		return err
	}
	if note := ignoredNote(res); note != "" {
		fmt.Fprintln(os.Stderr, "baton: "+note) // not on stdout, where the diff may be piped
	}
	return nil
}

// cmdApply applies a write run's diff to the main working copy, unstaged.
func cmdApply(args []string) error {
	fs := flag.NewFlagSet("baton apply", flag.ContinueOnError)
	keep := fs.Bool("keep", false, "keep the worktree and branch")
	id, err := parseID(fs, args)
	if err != nil {
		return err
	}
	lock, err := run.LockRun(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	res, err := run.Load(id)
	if err != nil {
		return err
	}
	if res.Mode != types.ModeWrite || res.Applied != 0 || res.Cleaned != "" {
		return fmt.Errorf("only an unapplied write run with its worktree can be applied")
	}
	if res.Worktree == "" {
		return fmt.Errorf("run %s never got a worktree: it failed before (see `baton show %s`)", res.ID, res.ID)
	}
	if err := worktree.Apply(res); err != nil {
		// Apply commits hand edits in the worktree before it applies: keep the record
		// pointing at that commit even when the apply itself fails.
		if serr := run.Save(res); serr != nil {
			return fmt.Errorf("%w (also, saving the record failed: %v)", err, serr)
		}
		return err
	}
	res.Applied = now()
	if !*keep {
		if err := worktree.Clean(res, false); err != nil {
			// The diff is already applied: say so, and leave the record applied but not
			// cleaned, so `baton clean` can finish the job.
			if serr := run.Save(res); serr != nil {
				return serr
			}
			return fmt.Errorf("applied the diff to %s, but the cleanup failed: %v (the run stays applied, not cleaned; retry with `baton clean %s`)", res.Repo, err, res.ID)
		}
	}
	if err := run.Save(res); err != nil {
		return err
	}
	fmt.Printf("Applied %s from %s to %s (not staged, not committed):\n", res.Diffstat, res.ID, res.Repo)
	for _, f := range res.Files {
		fmt.Printf("  %s\n", f)
	}
	return nil
}

// cmdClean removes a write run's worktree (and the branch).
func cmdClean(args []string) error {
	fs := flag.NewFlagSet("baton clean", flag.ContinueOnError)
	keepBranch := fs.Bool("keep-branch", false, "keep the branch")
	id, err := parseID(fs, args)
	if err != nil {
		return err
	}
	lock, err := run.LockRun(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	res, err := run.Load(id)
	if err != nil {
		return err
	}
	if res.Mode != types.ModeWrite {
		return fmt.Errorf("only write runs have a worktree")
	}
	if err := worktree.Clean(res, *keepBranch); err != nil {
		return err
	}
	if err := run.Save(res); err != nil {
		return err
	}
	if res.Cleaned == "nothing" {
		fmt.Printf("Nothing to remove for %s: it never got a worktree.\n", res.ID)
		return nil
	}
	fmt.Printf("Removed %s of %s.\n", res.Cleaned, res.ID)
	return nil
}

// noStatus is what a record with no status yet shows: running while a baton still holds
// the run, interrupted once none does.
func noStatus(id string) types.Status {
	if run.Alive(id) {
		return types.StatusRunning
	}
	return types.StatusInterrupted
}

// cmdList prints the recent runs.
func cmdList(args []string) error {
	if len(args) > 0 {
		return usageError{"list takes no arguments"}
	}
	var rows []string
	for _, res := range run.List() {
		state := ""
		switch {
		case res.Applied != 0:
			state = "applied"
		case res.Cleaned != "":
			state = "cleaned"
		case res.Mode == types.ModeWrite:
			state = "open"
		}
		status := run.StatusText(res.Status, res.Limit)
		if res.Mode == types.ModeReview && res.Verdict != "" {
			status = string(res.Verdict) // a review's verdict is what matters, not its status
		}
		if status == "" {
			// No status yet: the initial record saved at claim time.
			status = string(noStatus(res.ID))
		}
		where := res.Repo
		if where == "" {
			where = res.Dir
		}
		rows = append(rows, fmt.Sprintf("%-48s %-8s %-24s %-8s %s", res.ID, res.Mode, status, state, where))
	}
	if len(rows) > 30 {
		rows = rows[len(rows)-30:]
	}
	if len(rows) == 0 {
		fmt.Println("no runs")
	} else {
		fmt.Println(strings.Join(rows, "\n"))
	}
	return nil
}

// workersTable is the `baton workers` table as text: one line per configured worker,
// with a last column naming the worker's cooldown when it has one.
// `baton workers` prints it, and the lead's guide embeds it.
func workersTable(cfg config.Config) string {
	var b strings.Builder
	for _, w := range cfg.Workers {
		model := w.Model
		if model == "" {
			model = "-"
		}
		extra := strings.Join(w.Args, " ")
		if extra == "" {
			extra = "-"
		}
		cooling := "-"
		if until, reason, ok := run.Cooldown(w.Name); ok {
			cooling = fmt.Sprintf("cooling until %s (%s)", coolTime(until), reason)
		}
		fmt.Fprintf(&b, "%-16s %-8s %-24s %-8s %d %s %s\n", w.Name, w.CLI, model, w.Tier, w.Parallel, extra, cooling)
	}
	return b.String()
}

// cmdWorkers prints one line per configured worker.
func cmdWorkers(cfg config.Config, args []string) error {
	if len(args) > 0 {
		return usageError{"workers takes no arguments"}
	}
	fmt.Print(workersTable(cfg))
	return nil
}
