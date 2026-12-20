package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// The auto tests need workers that behave differently from each other in one test
// process (one fails with a quota message while another succeeds, one waits on a signal
// file), but the fakes' env vars are global to the test process. So each worker's
// command is a symlink named after its own fake, registered here: TestMain plays
// fakeCLIs[filepath.Base(os.Args[0])], and the name tells the fake which worker it is.
func init() {
	for _, name := range []string{"autofree", "autofree2", "autocheap", "autoscarce", "autoquota", "autorate", "autowait"} {
		name := name
		fakeCLIs[name] = func() int { return fakeAutoWorker(name) }
	}
}

// fakeAutoWorker plays the vibe fake under a per-worker name. It marks the worker as
// ran in BATON_FAKE_LOG (so a test can see which workers ran), and gives some names
// their own behaviour: autoquota fails with a quota message, autorate with a rate-limit
// one, autowait waits for the BATON_FAKE_SIGNAL file to appear before reporting.
func fakeAutoWorker(name string) int {
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		os.WriteFile(filepath.Join(log, name+"-ran"), []byte("ran\n"), 0o644)
	}
	switch name {
	case "autoquota":
		fmt.Fprintln(os.Stderr, "Error: out of vibe allowance for this month")
		return 1
	case "autorate":
		fmt.Fprintln(os.Stderr, "rate limit exceeded, retry soon")
		return 1
	case "autowait":
		signal := os.Getenv("BATON_FAKE_SIGNAL")
		for i := 0; i < 1200; i++ {
			if _, err := os.Stat(signal); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return fakeVibe(os.Args[1:])
}

// autoWorker is one worker in an auto test's config.
type autoWorker struct {
	name     string
	cli      string // default "vibe"
	tier     string
	parallel int    // default 1
	fake     string // the fake CLI name the worker's command symlink is named after
}

// setupAuto points the state, config and home dirs at temp dirs, writes a config with
// the given workers (each played by the test binary under its fake name), and replaces
// the sandbox with a pass-through. It returns the state dir.
func setupAuto(t *testing.T, workers ...autoWorker) string {
	t.Helper()
	stateDir := t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", t.TempDir())
	cfgDir := filepath.Join(configHome, "baton")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var toml strings.Builder
	for _, w := range workers {
		cli := w.cli
		if cli == "" {
			cli = "vibe"
		}
		parallel := w.parallel
		if parallel == 0 {
			parallel = 1
		}
		fmt.Fprintf(&toml, "[[worker]]\nname = %q\ncli = %q\ntier = %q\ncommand = %q\nparallel = %d\n\n",
			w.name, cli, w.tier, fakeCLICommand(t, w.fake), parallel)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		env := os.Environ()
		for k, v := range needs.Env {
			env = append(env, k+"="+v)
		}
		return argv, env, func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old })
	return stateDir
}

// captureStderr runs fn with os.Stderr redirected to a pipe and returns what fn wrote.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	fn()
	w.Close()
	os.Stderr = old
	out := <-done
	r.Close()
	return out
}

// waitForFile waits until path exists, failing the test after 30s.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 600; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

// ranReports whether the fake named name ran (its marker is in the log dir).
func ran(t *testing.T, logDir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(logDir, name+"-ran"))
	return err == nil
}

// TestAutoTierOrder is milestone 6b: routeAuto takes the first tier with an eligible
// worker — free over cheap and scarce, whatever the config order — and within the tier
// the workers in config order, waiting on that tier only.
func TestAutoTierOrder(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := config.Config{Workers: []config.Worker{
		{Name: "scarce1", CLI: "vibe", Tier: "scarce", Parallel: 1},
		{Name: "cheap1", CLI: "vibe", Tier: "cheap", Parallel: 1},
		{Name: "free1", CLI: "vibe", Tier: "free", Parallel: 1},
		{Name: "free2", CLI: "vibe", Tier: "free", Parallel: 1},
	}}
	// free beats cheap and scarce although it comes last in the config; within the
	// tier, config order decides (free1 before free2), and the pick is reported
	var w config.Worker
	var slot *run.Slot
	var err error
	out := captureStderr(t, func() { w, slot, err = routeAuto(cfg, "", nil) })
	if err != nil || w.Name != "free1" || slot == nil {
		t.Fatalf("free tier: %v, %v, %v", w, slot, err)
	}
	slot.Release()
	if !strings.Contains(out, "baton: auto picked free1 (tier free)") {
		t.Errorf("stderr lacks the pick note: %q", out)
	}
	// free1 busy: the wait stays in the tier and takes free2, not the cheap worker
	held, err := run.TrySlot("free1", 1)
	if err != nil || held == nil {
		t.Fatalf("hold free1: %v %v", held, err)
	}
	defer held.Release()
	w, slot, err = routeAuto(cfg, "", nil)
	if err != nil || w.Name != "free2" || slot == nil {
		t.Fatalf("free1 busy: %v, %v, %v", w, slot, err)
	}
	slot.Release()
	// every free worker excluded: the next tier down
	w, slot, err = routeAuto(cfg, "", map[string]bool{"free1": true, "free2": true})
	if err != nil || w.Name != "cheap1" || slot == nil {
		t.Fatalf("free excluded: %v, %v, %v", w, slot, err)
	}
	slot.Release()
	// only the scarce worker left
	w, slot, err = routeAuto(cfg, "", map[string]bool{"free1": true, "free2": true, "cheap1": true})
	if err != nil || w.Name != "scarce1" || slot == nil {
		t.Fatalf("only scarce: %v, %v, %v", w, slot, err)
	}
	slot.Release()
}

// TestAutoExplorePicksFreeTier is the tier order end to end: --to auto on explore picks
// the free worker although scarce and cheap come first in the config, and only that
// worker's fake runs.
func TestAutoExplorePicksFreeTier(t *testing.T) {
	state := setupAuto(t,
		autoWorker{name: "scarce1", tier: "scarce", fake: "autoscarce"},
		autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
		autoWorker{name: "free1", tier: "free", fake: "autofree"},
		autoWorker{name: "free2", tier: "free", fake: "autofree2"},
	)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--to", "auto")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, "baton: auto picked free1 (tier free)") {
		t.Errorf("stderr lacks the pick note:\n%s", stderr)
	}
	if !strings.Contains(stdout, `"worker": "free1"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	if res := loadResult(t, state, runID(t, state)); res["worker"] != "free1" {
		t.Errorf("record: %v", res)
	}
	if !ran(t, logDir, "autofree") || ran(t, logDir, "autofree2") || ran(t, logDir, "autocheap") || ran(t, logDir, "autoscarce") {
		t.Errorf("wrong workers ran: free %v free2 %v cheap %v scarce %v",
			ran(t, logDir, "autofree"), ran(t, logDir, "autofree2"), ran(t, logDir, "autocheap"), ran(t, logDir, "autoscarce"))
	}
}

// TestAutoTierCeiling is milestone 6b's ceiling: a tier is not a preference that spills.
// With the free worker's only slot held, auto waits for it and then fails with the busy
// error; the scarce worker never runs instead.
func TestAutoTierCeiling(t *testing.T) {
	state := setupAuto(t,
		autoWorker{name: "freebie", tier: "free", fake: "autofree"},
		autoWorker{name: "scarce", tier: "scarce", fake: "autoscarce"},
	)
	restore := run.SetSlotTiming(10*time.Millisecond, 300*time.Millisecond)
	t.Cleanup(restore)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	held, err := run.TrySlot("freebie", 1)
	if err != nil || held == nil {
		t.Fatalf("hold the free slot: %v %v", held, err)
	}
	defer held.Release()
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	start := time.Now()
	_, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--to", "auto")
	if code == 0 || !strings.Contains(stderr, "every freebie worker is busy; try later") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Errorf("failed after %v; auto should have waited out the slot wait", elapsed)
	}
	// the scarce worker never ran, and neither did the busy free one
	if ran(t, logDir, "autoscarce") {
		t.Errorf("the scarce worker ran although the free tier was only busy")
	}
	if ran(t, logDir, "autofree") {
		t.Errorf("the free worker ran although its slot was held")
	}
	entries, err := os.ReadDir(filepath.Join(state, "baton", "runs"))
	if err != nil || len(entries) != 0 {
		t.Errorf("runs created despite the busy error: %v %v", entries, err)
	}
}

// TestAutoCooling is milestone 6b: a cooling worker is not eligible, so the next tier is
// picked; when every worker is cooling the error names the earliest free-again time; when
// none is cooling but all are excluded, no worker can take the task.
func TestAutoCooling(t *testing.T) {
	cfg := config.Config{Workers: []config.Worker{
		{Name: "free1", CLI: "vibe", Tier: "free", Parallel: 1},
		{Name: "cheap1", CLI: "vibe", Tier: "cheap", Parallel: 1},
		{Name: "scarce1", CLI: "vibe", Tier: "scarce", Parallel: 1},
	}}
	t.Run("free cooling picks the next tier", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		if err := run.SetCooldown("free1", types.SpentQuota, float64(time.Now().Unix())+1800); err != nil {
			t.Fatal(err)
		}
		w, slot, err := routeAuto(cfg, "", nil)
		if err != nil || w.Name != "cheap1" || slot == nil {
			t.Fatalf("free cooling: %v, %v, %v", w, slot, err)
		}
		slot.Release()
	})
	t.Run("all cooling names the earliest", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		now := float64(time.Now().Unix())
		for name, until := range map[string]float64{"free1": now + 3600, "cheap1": now + 600, "scarce1": now + 1800} {
			if err := run.SetCooldown(name, types.SpentQuota, until); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err := routeAuto(cfg, "", nil)
		want := fmt.Sprintf("every worker is cooling down; the first is free again at %s (cheap1)", coolTime(now+600))
		if err == nil || err.Error() != want {
			t.Errorf("err %v, want %q", err, want)
		}
	})
	t.Run("all excluded", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		_, _, err := routeAuto(cfg, "", map[string]bool{"free1": true, "cheap1": true, "scarce1": true})
		if err == nil || err.Error() != "no worker can take this task" {
			t.Errorf("err %v", err)
		}
	})
}

// TestAutoWriteSkipsOptedOut is milestone 6b: for a write run (repo != "") an opted-out
// worker is not eligible, so auto picks the next free worker in config order.
func TestAutoWriteSkipsOptedOut(t *testing.T) {
	state := setupAuto(t,
		autoWorker{name: "free1", tier: "free", fake: "autofree"},
		autoWorker{name: "free2", tier: "free", fake: "autofree2"},
		autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
	)
	repo := newRepo(t)
	gitCmd(t, repo, "config", "baton.free1", "false")
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	stdout, stderr, code := runMain(t, "write", "--task", task, "--repo", repo, "--to", "auto")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, "baton: auto picked free2 (tier free)") {
		t.Errorf("stderr lacks the pick note:\n%s", stderr)
	}
	if !strings.Contains(stdout, `"worker": "free2"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	if res := loadResult(t, state, runID(t, state)); res["worker"] != "free2" {
		t.Errorf("record: %v", res)
	}
}

// TestAutoSlotHeldFromPickToRun is milestone 6b: the slot is held from the pick to the
// run, so while an auto run is going no second slot of that worker can be taken, and
// once the run returns the slot is free again.
func TestAutoSlotHeldFromPickToRun(t *testing.T) {
	setupAuto(t, autoWorker{name: "freebie", tier: "free", parallel: 1, fake: "autowait"})
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	signal := filepath.Join(t.TempDir(), "go")
	t.Setenv("BATON_FAKE_SIGNAL", signal)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Explore\nWhat?\n")
	done := make(chan int, 1)
	go func() {
		_, _, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--to", "auto")
		done <- code
	}()
	// the fake marks itself ran and then waits on the signal file, so the run is going
	waitForFile(t, filepath.Join(logDir, "autowait-ran"))
	if s, err := run.TrySlot("freebie", 1); err != nil || s != nil {
		t.Errorf("TrySlot while the auto run is going: slot %v, err %v (want nil, nil)", s, err)
	}
	writeFile(t, signal, "go\n")
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("explore: code %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the run never finished")
	}
	s, err := run.TrySlot("freebie", 1)
	if err != nil || s == nil {
		t.Errorf("TrySlot after the run: slot %v, err %v (want a slot)", s, err)
	}
	if s != nil {
		s.Release()
	}
}

// TestAutoFailoverExplore is milestone 6b's failover: an explore run picked by --to auto
// whose worker comes back spent moves the same task to the next pick, once, as a new
// run; the first stays as the failed record and only the final run's result prints.
func TestAutoFailoverExplore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fake  string
		what  string
		spent string
	}{
		{"quota", "autoquota", "hit its quota", types.SpentQuota},
		{"rate", "autorate", "is rate limited", types.SpentRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := setupAuto(t,
				autoWorker{name: "freebie", tier: "free", fake: tc.fake},
				autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
			)
			task := filepath.Join(t.TempDir(), "SPEC.md")
			writeFile(t, task, "# Explore\nWhat?\n")
			stdout, stderr, code := runMain(t, "explore", "--task", task, "--dir", t.TempDir(), "--to", "auto")
			if code != 0 {
				t.Fatalf("code %d, stderr %s", code, stderr)
			}
			if !strings.Contains(stderr, "baton: auto picked freebie (tier free)") {
				t.Errorf("stderr lacks the first pick:\n%s", stderr)
			}
			ids := runIDs(t, state)
			if len(ids) != 2 {
				t.Fatalf("runs: %v", ids)
			}
			var first, second string
			for _, id := range ids {
				switch loadResult(t, state, id)["worker"] {
				case "freebie":
					first = id
				case "cheap1":
					second = id
				}
			}
			if first == "" || second == "" {
				t.Fatalf("runs by worker: first %q second %q", first, second)
			}
			want := fmt.Sprintf("baton: freebie %s; moving the task to cheap1 (run %s)", tc.what, second)
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr lacks %q:\n%s", want, stderr)
			}
			// only the final run's result and report are printed
			if !strings.Contains(stdout, `"worker": "cheap1"`) || strings.Contains(stdout, `"worker": "freebie"`) {
				t.Errorf("stdout:\n%s", stdout)
			}
			if !strings.Contains(stdout, "fake report: investigated") {
				t.Errorf("stdout lacks the final report:\n%s", stdout)
			}
			// the first run stays as the failed, spent record; the second is done
			if res1 := loadResult(t, state, first); res1["status"] != "failed" || res1["spent"] != tc.spent {
				t.Errorf("first record: %v", res1)
			}
			if res2 := loadResult(t, state, second); res2["status"] != "done" || res2["spent"] != nil {
				t.Errorf("second record: %v", res2)
			}
			// the first worker is cooling down
			if _, reason, ok := run.Cooldown("freebie"); !ok {
				t.Errorf("freebie is not cooling down (reason %q)", reason)
			}
		})
	}
}

// TestAutoFailoverChallenge is the failover on challenge, which shares the explore path.
func TestAutoFailoverChallenge(t *testing.T) {
	// The first worker is the lead (no lead key), which a challenge never picks.
	state := setupAuto(t,
		autoWorker{name: "leader", tier: "free", fake: "autoscarce"},
		autoWorker{name: "freebie", tier: "free", fake: "autoquota"},
		autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
	)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	plan := challengePlan(t)
	stdout, stderr, code := runMain(t, "challenge", "--task", plan, "--dir", t.TempDir(), "--to", "auto")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	ids := runIDs(t, state)
	if len(ids) != 2 {
		t.Fatalf("runs: %v", ids)
	}
	var second string
	for _, id := range ids {
		if loadResult(t, state, id)["worker"] == "cheap1" {
			second = id
		}
	}
	want := fmt.Sprintf("baton: freebie hit its quota; moving the task to cheap1 (run %s)", second)
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
	if !strings.Contains(stdout, `"worker": "cheap1"`) || strings.Contains(stdout, `"worker": "freebie"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	if ran(t, logDir, "autoscarce") {
		t.Error("the lead's own worker ran its challenge")
	}
}

// TestAutoChallengeSkipsLead: --to auto on challenge never picks the lead's own worker,
// even when it is the only free one — the point is a second opinion.
func TestAutoChallengeSkipsLead(t *testing.T) {
	setupAuto(t,
		autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
		autoWorker{name: "leader", tier: "free", fake: "autofree"},
	)
	cfgPath := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "baton", "config.toml")
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cfgPath, "lead = \"leader\"\n\n"+string(b))
	_, stderr, code := runMain(t, "challenge", "--task", challengePlan(t), "--dir", t.TempDir(), "--to", "auto")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, "baton: auto picked cheap1 (tier cheap)") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// TestAutoFailoverWrite is milestone 6b's write half: a write run never fails over — its
// worktree and partial edits belong to the worker that made them — and its error says to
// start a new run with --to auto.
func TestAutoFailoverWrite(t *testing.T) {
	state := setupAuto(t,
		autoWorker{name: "freebie", tier: "free", fake: "autoquota"},
		autoWorker{name: "cheap1", tier: "cheap", fake: "autocheap"},
	)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	stdout, stderr, code := runMain(t, "write", "--task", task, "--repo", repo, "--to", "auto")
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, stderr)
	}
	ids := runIDs(t, state)
	if len(ids) != 1 {
		t.Fatalf("the write failed over: runs %v", ids)
	}
	res := loadResult(t, state, ids[0])
	if res["worker"] != "freebie" || res["spent"] != types.SpentQuota {
		t.Errorf("record: %v", res)
	}
	errStr, _ := res["error"].(string)
	if !strings.Contains(errStr, "; start a new run with --to auto to use another worker") {
		t.Errorf("error lacks the hint: %q", errStr)
	}
	if !strings.Contains(stdout, "start a new run with --to auto") {
		t.Errorf("stdout lacks the hint:\n%s", stdout)
	}
	if strings.Contains(stderr, "moving the task") {
		t.Errorf("the write failed over:\n%s", stderr)
	}
	if ran(t, logDir, "autocheap") {
		t.Errorf("the cheap worker ran although a write run never fails over")
	}
}

// TestPickReviewerSkipsCooling is milestone 6b: the default reviewer pick skips cooling
// workers and falls back to a cooling one only when nothing else is left, with the
// cooling warning.
func TestPickReviewerSkipsCooling(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := config.Config{Workers: []config.Worker{
		{Name: "mistral", CLI: "vibe"},
		{Name: "local", CLI: "vibe"},
		{Name: "claude", CLI: "claude"},
	}}
	now := float64(time.Now().Unix())
	// the different-cli candidate is cooling: the same-cli worker is picked instead
	if err := run.SetCooldown("claude", types.SpentQuota, now+1800); err != nil {
		t.Fatal(err)
	}
	w, err := pickReviewer(cfg, "mistral", "vibe", "")
	if err != nil || w.Name != "local" {
		t.Errorf("cooling different-cli candidate: %v, %v", w, err)
	}
	// every candidate cooling: the first is taken, with the cooling warning
	if err := run.SetCooldown("local", types.SpentRate, now+1800); err != nil {
		t.Fatal(err)
	}
	var w2 config.Worker
	var err2 error
	out := captureStderr(t, func() { w2, err2 = pickReviewer(cfg, "mistral", "vibe", "") })
	if err2 != nil || w2.Name != "claude" {
		t.Errorf("all candidates cooling: %v, %v", w2, err2)
	}
	if !strings.Contains(out, "claude is cooling down until") {
		t.Errorf("no cooling warning: %q", out)
	}
}

// TestReviewSkipsCoolingEndToEnd is the reviewer skip at the command level: with the
// different-cli worker cooling, the review goes to the remaining worker.
func TestReviewSkipsCoolingEndToEnd(t *testing.T) {
	state := setupAuto(t,
		autoWorker{name: "mistral", cli: "vibe", fake: "autofree"},
		autoWorker{name: "local", cli: "vibe", fake: "autofree2"},
		autoWorker{name: "claude", cli: "claude", fake: "claude"},
	)
	repo := newRepo(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Add a feature\nImplement it.\n")
	if _, stderr, code := runMain(t, "write", "--task", task, "--repo", repo, "--to", "mistral"); code != 0 {
		t.Fatalf("write: code %d, stderr %s", code, stderr)
	}
	authorID := runID(t, state)
	if err := run.SetCooldown("claude", types.SpentQuota, float64(time.Now().Unix())+1800); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runMain(t, "review", authorID); code != 0 {
		t.Fatalf("review: code %d, stderr %s", code, stderr)
	}
	var reviewWorker any
	for _, id := range runIDs(t, state) {
		if res := loadResult(t, state, id); res["of"] == authorID {
			reviewWorker = res["worker"]
		}
	}
	if reviewWorker != "local" {
		t.Errorf("review worker: %v, want local (claude is cooling)", reviewWorker)
	}
}

// TestAutoRechecksCooldownAfterWait: a worker that starts cooling down while auto waits
// for its slot (the run holding the slot came back spent) is not started; auto picks
// again and moves down a tier.
func TestAutoRechecksCooldownAfterWait(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	defer run.SetSlotTiming(20*time.Millisecond, 10*time.Second)()
	cfg := config.Config{Workers: []config.Worker{
		{Name: "free1", CLI: "vibe", Tier: "free", Parallel: 1},
		{Name: "cheap1", CLI: "vibe", Tier: "cheap", Parallel: 1},
	}}
	held, err := run.TrySlot("free1", 1)
	if err != nil || held == nil {
		t.Fatalf("hold free1: %v %v", held, err)
	}
	type pick struct {
		w    config.Worker
		slot *run.Slot
		err  error
	}
	done := make(chan pick, 1)
	go func() {
		w, slot, err := routeAuto(cfg, "", nil)
		done <- pick{w, slot, err}
	}()
	time.Sleep(100 * time.Millisecond) // auto is now waiting on free1's slot
	if err := run.SetCooldown("free1", types.SpentQuota, float64(time.Now().Add(time.Hour).Unix())); err != nil {
		t.Fatal(err)
	}
	held.Release()
	p := <-done
	if p.err != nil || p.w.Name != "cheap1" || p.slot == nil {
		t.Fatalf("got %v, %v, %v; want cheap1", p.w.Name, p.slot, p.err)
	}
	p.slot.Release()
}
