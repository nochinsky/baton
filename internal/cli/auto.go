package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/worktree"
)

// tierOrder is the order routeAuto tries the tiers in: free first, scarce last.
var tierOrder = []string{"free", "cheap", "scarce"}

// routeAuto picks the worker for --to auto and holds one of its parallel slots, which
// the caller releases when the run returns. A tier is a ceiling, not a preference that
// spills: the first tier with at least one eligible worker is waited on (AcquireAny, in
// config order), and the next tier is used only when every worker of the better tiers
// is cooling down, excluded or opted out — a busy free worker means waiting for it,
// never running on a scarce plan instead. Eligible workers are not in exclude, not
// cooling down, and not opted out of dir (the write run's repo, or the read-only run's
// workdir; OptedOut is false outside a git repo).
func routeAuto(cfg config.Config, dir string, exclude map[string]bool) (config.Worker, *run.Slot, error) {
	var eligible []config.Worker
	type cooling struct {
		name  string
		until float64
	}
	var coolingWorkers []cooling
	for _, w := range cfg.Workers {
		if exclude[w.Name] {
			continue
		}
		if until, _, ok := run.Cooldown(w.Name); ok {
			coolingWorkers = append(coolingWorkers, cooling{w.Name, until})
			continue
		}
		if worktree.OptedOut(dir, w.Name) {
			continue
		}
		eligible = append(eligible, w)
	}
	if len(eligible) == 0 {
		if len(coolingWorkers) > 0 {
			first := coolingWorkers[0]
			for _, c := range coolingWorkers {
				if c.until < first.until {
					first = c
				}
			}
			return config.Worker{}, nil, fmt.Errorf("every worker is cooling down; the first is free again at %s (%s)", coolTime(first.until), first.name)
		}
		return config.Worker{}, nil, fmt.Errorf("no worker can take this task")
	}
	for _, tier := range tierOrder {
		var tierWorkers []config.Worker
		for _, w := range eligible {
			wt := w.Tier
			if wt == "" {
				wt = "cheap" // the default config validation sets
			}
			if wt == tier {
				tierWorkers = append(tierWorkers, w)
			}
		}
		if len(tierWorkers) == 0 {
			continue
		}
		i, slot, err := run.AcquireAny(tierWorkers)
		if err != nil {
			return config.Worker{}, nil, err
		}
		w := tierWorkers[i]
		if _, _, ok := run.Cooldown(w.Name); ok {
			// It started cooling down while we waited for its slot (the run that held
			// the slot came back spent): pick again rather than start it on a spent
			// account. Each round finds one more worker cooling, so this ends.
			slot.Release()
			return routeAuto(cfg, dir, exclude)
		}
		fmt.Fprintf(os.Stderr, "baton: auto picked %s (tier %s)\n", w.Name, tier)
		return w, slot, nil
	}
	return config.Worker{}, nil, fmt.Errorf("no worker can take this task")
}

// readOnlyTask is what a failover re-run needs of the first run's task.
type readOnlyTask struct {
	task    []byte
	title   string // the record's title (challenge); "" for explore
	prompt  string
	workdir string
	addDirs []string
	budget  budget
	exclude []string // workers the re-pick must also skip (challenge: the lead)
}

// rerunSpent is the --to auto failover for a read-only run (explore, challenge) whose
// worker came back spent: it picks again without that worker and runs the same task
// once more as a new run, so the first stays as the failed record. It prints the moving
// note on stderr and returns the new run's record and report. When no other worker can
// take the task it returns a nil record and the caller prints the first run's result as
// today. At most one failover: the caller does not re-enter it for the new run. A write
// run never fails over — its worktree and partial edits belong to the worker that made
// them.
func rerunSpent(cfg config.Config, first *run.Record, rt readOnlyTask) (*run.Record, string, error) {
	exclude := map[string]bool{first.Worker: true}
	for _, name := range rt.exclude {
		exclude[name] = true
	}
	w2, slot2, err := routeAuto(cfg, rt.workdir, exclude)
	if err != nil {
		fmt.Fprintf(os.Stderr, "baton: no other worker can take the task: %v\n", err)
		return nil, "", nil
	}
	// Held from the pick to the run; released when runWorker returns (below) and again
	// on any earlier return.
	defer slot2.Release()
	ad, err := adapter.For(w2.CLI)
	if err != nil {
		return nil, "", err
	}
	id2, err := run.ClaimID("", string(rt.task))
	if err != nil {
		return nil, "", err
	}
	what := "hit its quota"
	if first.Spent == types.SpentRate {
		what = "is rate limited"
	}
	fmt.Fprintf(os.Stderr, "baton: %s %s; moving the task to %s (run %s)\n", first.Worker, what, w2.Name, id2)
	res2 := &run.Record{
		ID:      id2,
		Mode:    first.Mode,
		Worker:  w2.Name,
		Dir:     first.Dir,
		Title:   rt.title,
		Created: now(),
	}
	// As for the first run: the record exists from the claim, with no status yet, so a
	// run that is still going is never pruned.
	if err := run.Save(res2); err != nil {
		return nil, "", err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(runsDir, id2, "task.md"), rt.task, 0o644); err != nil {
		return nil, "", err
	}
	report2, err := runWorker(runRequest{
		res: res2, worker: w2, adapter: ad,
		prompt: rt.prompt, workdir: rt.workdir,
		mode: first.Mode, budget: rt.budget, addDirs: rt.addDirs,
		slot: slot2,
	})
	slot2.Release()
	if err != nil {
		return nil, "", failRun(res2, err)
	}
	if err := run.Save(res2); err != nil {
		return nil, "", err
	}
	return res2, report2, nil
}
