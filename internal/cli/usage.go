package cli

import (
	"cmp"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// usageKeptDays is how many days run records are kept (run.Prune forgets finished
// runs after this many), so --days beyond it counts no older days.
const usageKeptDays = 14

// cmdUsage prints runs, failed runs, tokens and cost per worker per day over the
// last --days days (default 7), newest day first, then a total per worker over the
// period. A record holds only the final attempt's usage — a transient retry's first
// attempt is not counted — and a run with no usage (failed before the worker ran, a
// live run) counts as a run but adds no tokens.
func cmdUsage(args []string) error {
	fs := flag.NewFlagSet("baton usage", flag.ContinueOnError)
	ndays := fs.Int("days", 7, "days to look back")
	worker := fs.String("worker", "", "limit to one worker")
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{"usage takes no arguments"}
	}
	if *ndays < 1 {
		return usageError{"--days must be at least 1"}
	}
	if *ndays > usageKeptDays {
		fmt.Fprintf(os.Stderr, "baton: runs are kept %d days; older days are not counted\n", usageKeptDays)
	}
	// The period is today and the previous --days-1 days, by local date.
	now := time.Now()
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -(*ndays - 1))

	byDay := map[string]map[string]*usageTotals{} // local date -> worker -> totals
	total := map[string]*usageTotals{}
	for _, r := range run.List() {
		if *worker != "" && r.Worker != *worker {
			continue
		}
		t := time.Unix(int64(r.Created), 0).Local()
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
		if day.Before(cutoff) {
			continue
		}
		key := day.Format("2006-01-02")
		if byDay[key] == nil {
			byDay[key] = map[string]*usageTotals{}
		}
		dt := byDay[key][r.Worker]
		if dt == nil {
			dt = &usageTotals{}
			byDay[key][r.Worker] = dt
		}
		dt.add(r)
		tt := total[r.Worker]
		if tt == nil {
			tt = &usageTotals{}
			total[r.Worker] = tt
		}
		tt.add(r)
	}
	if len(byDay) == 0 {
		fmt.Println("no runs")
		return nil
	}
	days := slices.Sorted(maps.Keys(byDay))
	slices.Reverse(days) // newest day first
	for i, d := range days {
		if i > 0 {
			fmt.Println()
		}
		fmt.Println(d)
		printUsageLines(byDay[d])
	}
	fmt.Printf("\ntotal (%d %s)\n", *ndays, plural(*ndays, "day"))
	printUsageLines(total)
	return nil
}

// usageTotals is one worker's accumulated runs and usage, for one day or for the
// whole period.
type usageTotals struct {
	runs   int
	failed int
	in     int64
	cached int64
	out    int64
	cost   float64
	costed int // runs that reported a cost
}

// add folds one run's record into the totals. A run with no usage counts as a run
// but adds no tokens.
func (t *usageTotals) add(r *run.Record) {
	t.runs++
	if r.Status == types.StatusFailed {
		t.failed++
	}
	if r.Usage == nil {
		return
	}
	if r.Usage.InputTokens != nil {
		t.in += *r.Usage.InputTokens
	}
	if r.Usage.CachedInputTokens != nil {
		t.cached += *r.Usage.CachedInputTokens
	}
	if r.Usage.OutputTokens != nil {
		t.out += *r.Usage.OutputTokens
	}
	if r.Usage.CostUSD != nil {
		t.cost += *r.Usage.CostUSD
		t.costed++
	}
}

// costText formats the accumulated cost: "-" when no run reported one, the sum with
// a trailing "+" when only some of the runs did.
func (t *usageTotals) costText() string {
	if t.costed == 0 {
		return "-"
	}
	s := fmt.Sprintf("$%.2f", t.cost)
	if t.costed < t.runs {
		s += "+"
	}
	return s
}

// printUsageLines prints one section's per-worker lines, the columns aligned within
// the section, workers with the most runs first (ties broken by name).
func printUsageLines(byWorker map[string]*usageTotals) {
	workers := slices.Sorted(maps.Keys(byWorker))
	slices.SortFunc(workers, func(a, b string) int {
		if c := cmp.Compare(byWorker[b].runs, byWorker[a].runs); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	type row struct{ name, runs, in, out, cost string }
	rows := make([]row, 0, len(workers))
	var wName, wRuns, wIn, wOut int
	for _, w := range workers {
		t := byWorker[w]
		runs := fmt.Sprintf("%d %s", t.runs, plural(t.runs, "run"))
		if t.failed > 0 {
			runs += fmt.Sprintf(" (%d failed)", t.failed)
		}
		in := "in " + formatTokens(t.in)
		if t.cached > 0 {
			in += " (cached " + formatTokens(t.cached) + ")"
		}
		r := row{w, runs, in, "out " + formatTokens(t.out), t.costText()}
		rows = append(rows, r)
		wName = max(wName, len(r.name))
		wRuns = max(wRuns, len(r.runs))
		wIn = max(wIn, len(r.in))
		wOut = max(wOut, len(r.out))
	}
	for _, r := range rows {
		fmt.Printf("  %-*s  %-*s  %-*s  %-*s  %s\n", wName, r.name, wRuns, r.runs, wIn, r.in, wOut, r.out, r.cost)
	}
}

// formatTokens formats a token count as 999, 9.1k or 8.2M: one decimal under 10 of
// the unit, none above.
func formatTokens(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	unit, div := "k", 1e3
	if n >= 999_500 { // from here "k" would round up to "1000k"
		unit, div = "M", 1e6
	}
	v := float64(n) / div
	if v < 10 {
		return strconv.FormatFloat(v, 'f', 1, 64) + unit
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + unit
}

// plural returns the word singular for n == 1, plural otherwise: "1 run", "2 runs".
func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
