package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// TestSpentQuotaEndToEnd is milestone 6a: a worker that fails with a quota message puts
// itself in a cooldown, and the run's record says so — the spent field, the error
// prefixed with the cooldown note, `baton workers` and `baton show`.
func TestSpentQuotaEndToEnd(t *testing.T) {
	state := setup(t)
	t.Setenv("BATON_FAKE_STDERR", "Error: out of vibe allowance for this month")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("a failed run still completes the command: code %d, stderr %s", code, stderr)
	}
	for _, want := range []string{`"status": "failed"`, `"spent": "quota"`, "mistral hit its quota (cooling down until"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["spent"] != "quota" {
		t.Errorf("result spent: %v", res["spent"])
	}
	// the cooldown is recorded, for the quota default of 30 minutes (no reset time
	// in the message)
	until, reason, ok := run.Cooldown("mistral")
	if !ok || reason != types.SpentQuota {
		t.Fatalf("Cooldown: until %v reason %q ok %v", until, reason, ok)
	}
	now := float64(time.Now().Unix())
	if until < now+1700 || until > now+1900 {
		t.Errorf("cooldown until %v, want about now+30min (%v)", until, now)
	}
	if _, err := os.Stat(filepath.Join(state, "baton", "cooldown", "mistral.json")); err != nil {
		t.Errorf("cooldown file: %v", err)
	}
	// the record's error is the cooldown note, then the CLI's text
	wantErr := fmt.Sprintf("mistral hit its quota (cooling down until %s): Error: out of vibe allowance for this month", coolTime(until))
	if res["error"] != wantErr {
		t.Errorf("error:\n got %q\nwant %q", res["error"], wantErr)
	}
	// show prints it too
	sout, _, code := runMain(t, "show", id)
	if code != 0 || !strings.Contains(sout, wantErr) || !strings.Contains(sout, `"spent": "quota"`) {
		t.Errorf("show: code %d\n%s", code, sout)
	}
	// workers names the cooldown in its last column
	wout, _, code := runMain(t, "workers")
	wantCol := fmt.Sprintf("cooling until %s (quota)", coolTime(until))
	if code != 0 || !strings.Contains(wout, wantCol) {
		t.Errorf("workers: code %d, want column %q:\n%s", code, wantCol, wout)
	}
}

// TestSpentRateEndToEnd is milestone 6a's rate half: a rate-limited worker cools down
// for the rate default of 2 minutes and the error says "is rate limited".
func TestSpentRateEndToEnd(t *testing.T) {
	state := setup(t)
	t.Setenv("BATON_FAKE_STDERR", "rate limit exceeded, retry soon")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, `"spent": "rate"`) || !strings.Contains(stdout, "mistral is rate limited (cooling down until") {
		t.Errorf("stdout:\n%s", stdout)
	}
	until, reason, ok := run.Cooldown("mistral")
	if !ok || reason != types.SpentRate {
		t.Fatalf("Cooldown: until %v reason %q ok %v", until, reason, ok)
	}
	now := float64(time.Now().Unix())
	if until < now+90 || until > now+150 {
		t.Errorf("cooldown until %v, want about now+2min (%v)", until, now)
	}
	res := loadResult(t, state, runID(t, state))
	wantErr := fmt.Sprintf("mistral is rate limited (cooling down until %s): rate limit exceeded, retry soon", coolTime(until))
	if res["error"] != wantErr {
		t.Errorf("error:\n got %q\nwant %q", res["error"], wantErr)
	}
}

// TestExplicitToOnCoolingWorkerWarns is milestone 6a: an explicit --to on a cooling
// worker still runs (explicit means explicit), but first prints the stderr note; so
// does the default pick, which would otherwise rerun a cooling worker in silence.
func TestExplicitToOnCoolingWorkerWarns(t *testing.T) {
	setup(t)
	until := float64(time.Now().Unix()) + 1800
	if err := run.SetCooldown("mistral", types.SpentQuota, until); err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--to", "mistral")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	want := fmt.Sprintf("baton: mistral is cooling down until %s (quota); running it anyway", coolTime(until))
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
	if !strings.Contains(stdout, `"status": "done"`) {
		t.Errorf("the explicit run did not happen:\n%s", stdout)
	}
	// no --to: the default pick warns the same way
	_, stderr, code = runMain(t, "explore", "--task", task, "--dir", t.TempDir())
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, want) {
		t.Errorf("the default pick did not warn:\n%s", stderr)
	}
}

// TestExplicitByOnCoolingWorkerWarns is milestone 6a's --by half: an explicit --by on a
// cooling reviewer still reviews, with the stderr note first.
func TestExplicitByOnCoolingWorkerWarns(t *testing.T) {
	state, repo := setupReview(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	id := runID(t, state)
	until := float64(time.Now().Unix()) + 1800
	if err := run.SetCooldown("claude", types.SpentRate, until); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runMain(t, "review", id, "--by", "claude")
	if code != 0 {
		t.Fatalf("review: code %d, stderr %s", code, stderr)
	}
	want := fmt.Sprintf("baton: claude is cooling down until %s (rate); running it anyway", coolTime(until))
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}

// TestWorkersCoolingColumn is milestone 6a: `baton workers` ends each line with the
// worker's cooldown or "-".
func TestWorkersCoolingColumn(t *testing.T) {
	setup(t)
	stdout, _, code := runMain(t, "workers")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	fields := strings.Fields(stdout)
	if got := fields[len(fields)-1]; got != "-" {
		t.Errorf("last column %q, want -:\n%s", got, stdout)
	}
	if strings.Contains(stdout, "cooling until") {
		t.Errorf("no cooldown, yet the column names one:\n%s", stdout)
	}
	until := float64(time.Now().Unix()) + 1800
	if err := run.SetCooldown("mistral", types.SpentQuota, until); err != nil {
		t.Fatal(err)
	}
	stdout, _, code = runMain(t, "workers")
	want := fmt.Sprintf("cooling until %s (quota)", coolTime(until))
	if code != 0 || !strings.Contains(stdout, want) {
		t.Errorf("workers: code %d, want %q:\n%s", code, want, stdout)
	}
	if err := run.SetCooldown("mistral", types.SpentRate, until); err != nil {
		t.Fatal(err)
	}
	stdout, _, code = runMain(t, "workers")
	want = fmt.Sprintf("cooling until %s (rate)", coolTime(until))
	if code != 0 || !strings.Contains(stdout, want) {
		t.Errorf("workers: code %d, want %q:\n%s", code, want, stdout)
	}
}

// TestDoctorCoolingNote is milestone 6a: `baton doctor` prints an ok-level note per
// cooling worker, not a failure.
func TestDoctorCoolingNote(t *testing.T) {
	t.Setenv("BATON_FAKE_CLI", "1")
	setupDoctor(t, fmt.Sprintf("[[worker]]\nname = \"fake\"\ncli = \"vibe\"\ncommand = %q\n", os.Args[0]))
	until := float64(time.Now().Unix()) + 1800
	if err := run.SetCooldown("fake", types.SpentQuota, until); err != nil {
		t.Fatal(err)
	}
	stdout, _, code := runMain(t, "doctor")
	if code != 0 {
		t.Errorf("code %d, want 0:\n%s", code, stdout)
	}
	want := fmt.Sprintf("ok   note worker fake: cooling down until %s (quota)", coolTime(until))
	if !strings.Contains(stdout, want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}
	if strings.Contains(stdout, "FAIL") {
		t.Errorf("the note is not a failure:\n%s", stdout)
	}
}

// TestSpentClearedByALaterRound: the record describes the latest round, so a write
// round that hit the quota and a later --continue round that went well leaves no
// spent mark or error behind.
func TestSpentClearedByALaterRound(t *testing.T) {
	state, repo := setupReview(t)
	t.Setenv("BATON_FAKE_STDERR", "Error: out of vibe allowance for this month")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	runMain(t, "write", "--task", task, "--repo", repo)
	id := runID(t, state)
	if res := loadResult(t, state, id); res["spent"] != "quota" {
		t.Fatalf("first round: spent %v", res["spent"])
	}
	t.Setenv("BATON_FAKE_STDERR", "")
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "Try again.\n")
	// the worker is cooling down, but an explicit (or the run's own) worker still runs
	if _, stderr, code := runMain(t, "write", "--continue", id, "--task", more); code != 0 {
		t.Fatalf("continue: code %d, stderr %s", code, stderr)
	}
	res := loadResult(t, state, id)
	if res["spent"] != nil || res["error"] != nil {
		t.Errorf("a good round kept the earlier failure: spent %v, error %v", res["spent"], res["error"])
	}
}

func TestCoolTimeAt(t *testing.T) {
	now := time.Date(2026, 12, 20, 22, 0, 0, 0, time.Local)
	for _, c := range []struct {
		until time.Time
		want  string
	}{
		{time.Date(2026, 12, 20, 22, 30, 0, 0, time.Local), "22:30"},
		{time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local), "Mon Dec 21 00:00"},
		{time.Date(2026, 12, 27, 9, 5, 0, 0, time.Local), "Sun Dec 27 09:05"},
	} {
		if got := coolTimeAt(float64(c.until.Unix()), now); got != c.want {
			t.Errorf("coolTimeAt(%v) = %q, want %q", c.until, got, c.want)
		}
	}
}
