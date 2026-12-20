package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// usageTestCreated is the Created value of a run at noon local time, daysAgo days
// before today: noon keeps the local date unambiguous around midnight and DST
// changes.
func usageTestCreated(daysAgo int) float64 {
	now := time.Now()
	d := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.Local).AddDate(0, 0, -daysAgo)
	return float64(d.Unix())
}

// usageTestDay is the local date label of a run usageTestCreated daysAgo days ago.
func usageTestDay(daysAgo int) string {
	return time.Unix(int64(usageTestCreated(daysAgo)), 0).Local().Format("2006-01-02")
}

func usageInt64(n int64) *int64       { return &n }
func usageFloat64(f float64) *float64 { return &f }

// saveUsageRun saves a record for the usage tests.
func saveUsageRun(t *testing.T, r *run.Record) {
	t.Helper()
	if err := run.Save(r); err != nil {
		t.Fatal(err)
	}
}

// usageLineWith is the first output line containing sub, or "" when no line does.
func usageLineWith(out, sub string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}

func TestUsageGroupsByDayAndWorker(t *testing.T) {
	setup(t)
	today := usageTestCreated(0)
	saveUsageRun(t, &run.Record{ID: "0101-000001-a", Mode: types.ModeExplore, Worker: "mistral", Status: types.StatusDone, Created: today,
		Usage: &adapter.Usage{InputTokens: usageInt64(8_000_000), CachedInputTokens: usageInt64(7_900_000), OutputTokens: usageInt64(210_000)}})
	saveUsageRun(t, &run.Record{ID: "0101-000002-b", Mode: types.ModeExplore, Worker: "mistral", Status: types.StatusFailed, Created: today + 1,
		Usage: &adapter.Usage{InputTokens: usageInt64(200_000), OutputTokens: usageInt64(5_000), CostUSD: usageFloat64(0.50)}})
	saveUsageRun(t, &run.Record{ID: "0101-000003-c", Mode: types.ModeExplore, Worker: "claude", Status: types.StatusDone, Created: today + 2,
		Usage: &adapter.Usage{InputTokens: usageInt64(412_000), CachedInputTokens: usageInt64(300_000), OutputTokens: usageInt64(9_100), CostUSD: usageFloat64(0.71)}})
	saveUsageRun(t, &run.Record{ID: "0101-000004-d", Mode: types.ModeExplore, Worker: "mistral", Status: types.StatusDone, Created: usageTestCreated(1),
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000_000), CachedInputTokens: usageInt64(900_000), OutputTokens: usageInt64(100_000), CostUSD: usageFloat64(0.20)}})

	stdout, stderr, code := runMain(t, "usage")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	// both days print, newest first
	newest, oldest := strings.Index(stdout, usageTestDay(0)), strings.Index(stdout, usageTestDay(1))
	if newest < 0 || oldest < 0 {
		t.Fatalf("stdout lacks a day header:\n%s", stdout)
	}
	if newest > oldest {
		t.Errorf("the older day prints before the newer one:\n%s", stdout)
	}
	// per day and worker: runs, failed, tokens, cost
	for _, want := range []string{
		"2 runs (1 failed)", "in 8.2M (cached 7.9M)", "out 215k", "$0.50+",
		"1 run", "in 412k (cached 300k)", "out 9.1k", "$0.71",
		"in 1.0M (cached 900k)", "out 100k", "$0.20",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "$0.71+") {
		t.Errorf("claude reported a cost on every run, yet the sum is marked +:\n%s", stdout)
	}
	// within a day the worker with more runs prints first
	if strings.Index(stdout, "mistral") > strings.Index(stdout, "claude") {
		t.Errorf("claude (1 run) prints before mistral (2 runs):\n%s", stdout)
	}
	// the total line per worker over the period
	for _, want := range []string{"total (7 days)", "3 runs (1 failed)", "in 9.2M (cached 8.8M)", "out 315k", "$0.70+"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks the total %q:\n%s", want, stdout)
		}
	}
}

func TestUsageCostMarks(t *testing.T) {
	setup(t)
	created := usageTestCreated(0)
	// no run reported a cost: "-"
	saveUsageRun(t, &run.Record{ID: "0101-000010-none", Mode: types.ModeExplore, Worker: "none", Status: types.StatusDone, Created: created,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000), OutputTokens: usageInt64(100)}})
	// only some runs reported a cost: the sum with a trailing "+"
	saveUsageRun(t, &run.Record{ID: "0101-000011-some1", Mode: types.ModeExplore, Worker: "some", Status: types.StatusDone, Created: created,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000), CostUSD: usageFloat64(0.30)}})
	saveUsageRun(t, &run.Record{ID: "0101-000012-some2", Mode: types.ModeExplore, Worker: "some", Status: types.StatusDone, Created: created + 1,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000)}})
	// every run reported a cost: the plain sum
	saveUsageRun(t, &run.Record{ID: "0101-000013-all1", Mode: types.ModeExplore, Worker: "all", Status: types.StatusDone, Created: created,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000), CostUSD: usageFloat64(0.10)}})
	saveUsageRun(t, &run.Record{ID: "0101-000014-all2", Mode: types.ModeExplore, Worker: "all", Status: types.StatusDone, Created: created + 1,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000), CostUSD: usageFloat64(0.25)}})

	stdout, stderr, code := runMain(t, "usage")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if line := usageLineWith(stdout, "none"); !strings.HasSuffix(strings.TrimSpace(line), "-") {
		t.Errorf("no cost reported, want a line ending in -: %q", line)
	}
	if line := usageLineWith(stdout, "some"); !strings.HasSuffix(strings.TrimSpace(line), "$0.30+") {
		t.Errorf("only some runs reported a cost, want $0.30+: %q", line)
	}
	if !strings.Contains(stdout, "$0.35") || strings.Contains(stdout, "$0.35+") {
		t.Errorf("every run reported a cost, want a plain $0.35:\n%s", stdout)
	}
}

func TestUsageDaysCutoff(t *testing.T) {
	setup(t)
	for daysAgo := 0; daysAgo <= 10; daysAgo++ {
		saveUsageRun(t, &run.Record{
			ID: fmt.Sprintf("0101-0000%02d-d%02d", daysAgo, daysAgo), Mode: types.ModeExplore,
			Worker: "mistral", Status: types.StatusDone, Created: usageTestCreated(daysAgo),
			Usage: &adapter.Usage{InputTokens: usageInt64(1_000)},
		})
	}
	// the default 7 days: today and the 6 previous days, not day 7 or older
	stdout, stderr, code := runMain(t, "usage")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	for daysAgo := 0; daysAgo <= 6; daysAgo++ {
		if !strings.Contains(stdout, usageTestDay(daysAgo)) {
			t.Errorf("stdout lacks day %d (%s):\n%s", daysAgo, usageTestDay(daysAgo), stdout)
		}
	}
	for daysAgo := 7; daysAgo <= 10; daysAgo++ {
		if strings.Contains(stdout, usageTestDay(daysAgo)) {
			t.Errorf("stdout shows day %d (%s), outside the default 7 days:\n%s", daysAgo, usageTestDay(daysAgo), stdout)
		}
	}
	if !strings.Contains(stdout, "total (7 days)") {
		t.Errorf("stdout lacks the total header:\n%s", stdout)
	}
	if strings.Contains(stderr, "kept 14 days") {
		t.Errorf("the default --days prints the over-14 note: %q", stderr)
	}
	// --days 3 cuts off day 3
	stdout, _, code = runMain(t, "usage", "--days", "3")
	if code != 0 {
		t.Fatalf("--days 3: code %d", code)
	}
	for daysAgo := 0; daysAgo <= 2; daysAgo++ {
		if !strings.Contains(stdout, usageTestDay(daysAgo)) {
			t.Errorf("--days 3: stdout lacks day %d:\n%s", daysAgo, stdout)
		}
	}
	if strings.Contains(stdout, usageTestDay(3)) {
		t.Errorf("--days 3: stdout shows day 3:\n%s", stdout)
	}
	if !strings.Contains(stdout, "total (3 days)") {
		t.Errorf("--days 3: stdout lacks the total header:\n%s", stdout)
	}
	// over 14 days: a one-line note on stderr
	_, stderr, code = runMain(t, "usage", "--days", "20")
	if code != 0 || !strings.Contains(stderr, "baton: runs are kept 14 days; older days are not counted") {
		t.Errorf("--days 20: code %d, stderr %q", code, stderr)
	}
	// 14 is not over 14: no note
	_, stderr, code = runMain(t, "usage", "--days", "14")
	if code != 0 || strings.Contains(stderr, "kept 14 days") {
		t.Errorf("--days 14: code %d, stderr %q", code, stderr)
	}
	// --days 0 is a usage error
	if _, _, code = runMain(t, "usage", "--days", "0"); code != 2 {
		t.Errorf("--days 0: code %d, want 2", code)
	}
}

func TestUsageWorkerFilter(t *testing.T) {
	setup(t)
	created := usageTestCreated(0)
	saveUsageRun(t, &run.Record{ID: "0101-000020-m", Mode: types.ModeExplore, Worker: "mistral", Status: types.StatusDone, Created: created,
		Usage: &adapter.Usage{InputTokens: usageInt64(1_000)}})
	saveUsageRun(t, &run.Record{ID: "0101-000021-c", Mode: types.ModeExplore, Worker: "claude", Status: types.StatusDone, Created: created,
		Usage: &adapter.Usage{InputTokens: usageInt64(2_000)}})
	stdout, stderr, code := runMain(t, "usage", "--worker", "claude")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, "claude") {
		t.Errorf("stdout lacks claude:\n%s", stdout)
	}
	if strings.Contains(stdout, "mistral") {
		t.Errorf("--worker claude still shows mistral:\n%s", stdout)
	}
	// a worker with no runs in the period
	stdout, _, code = runMain(t, "usage", "--worker", "nobody")
	if code != 0 || !strings.Contains(stdout, "no runs") {
		t.Errorf("--worker nobody: code %d\n%s", code, stdout)
	}
}

func TestUsageLiveRunCountsAsRun(t *testing.T) {
	setup(t)
	// a live record: claimed and saved, no status yet and no usage
	saveUsageRun(t, &run.Record{ID: "0101-000030-live", Mode: types.ModeWrite, Worker: "mistral", Created: usageTestCreated(0)})
	stdout, stderr, code := runMain(t, "usage")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	line := usageLineWith(stdout, "mistral")
	for _, want := range []string{"1 run", "in 0", "out 0"} {
		if !strings.Contains(line, want) {
			t.Errorf("the live run's line lacks %q: %q", want, line)
		}
	}
	if strings.Contains(line, "failed") {
		t.Errorf("a live run is not a failed run: %q", line)
	}
	if !strings.HasSuffix(strings.TrimSpace(line), "-") {
		t.Errorf("no run reported a cost, want a line ending in -: %q", line)
	}
}

func TestFormatTokens(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want string
	}{
		{0, "0"}, {999, "999"}, {1000, "1.0k"}, {9100, "9.1k"}, {10000, "10k"},
		{210000, "210k"}, {412000, "412k"}, {802000, "802k"},
		{1000000, "1.0M"}, {8200000, "8.2M"}, {9500000, "9.5M"}, {10000000, "10M"},
		{31000000, "31M"}, {999499, "999k"}, {999500, "1.0M"}, {999999, "1.0M"},
	} {
		if got := formatTokens(c.n); got != c.want {
			t.Errorf("formatTokens(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}
