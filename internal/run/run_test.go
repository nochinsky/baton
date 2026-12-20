package run

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// runsDir returns the runs directory, failing the test when it cannot be determined.
func runsDir(t *testing.T) string {
	t.Helper()
	dir, err := RunsDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNewID(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id, err := NewID("# My Task Title\nsome text\n")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d{4}-\d{6}-my-task-title$`).MatchString(id) {
		t.Errorf("id %q", id)
	}
	if info, err := os.Stat(filepath.Join(runsDir(t), id)); err != nil || !info.IsDir() {
		t.Errorf("run dir not claimed: %v", err)
	}
	id2, err := NewID("# My Task Title\n")
	if err != nil {
		t.Fatal(err)
	}
	if id2 == id {
		t.Errorf("ids collide: %q", id)
	}
	// no words in the first line → "task"
	id3, err := NewID("!!!\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(id3, "-task") {
		t.Errorf("id3 %q", id3)
	}
}

func TestClaimID(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id, err := ClaimID("my-run.1_x", "task")
	if err != nil || id != "my-run.1_x" {
		t.Fatalf("claim: %q %v", id, err)
	}
	if _, err := ClaimID("my-run.1_x", "task"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("re-claim: %v", err)
	}
	for _, bad := range []string{"a/b", "a b", strings.Repeat("a", 81)} {
		if _, err := ClaimID(bad, "task"); err == nil {
			t.Errorf("claim %q: expected error", bad)
		}
	}
	if id, err := ClaimID("", "# Hi\n"); err != nil || id == "" {
		t.Errorf("fresh: %q %v", id, err)
	}
}

// TestClaimIDConcurrent is fix 4: the claim is a single mkdir, so of many concurrent
// claims of the same id exactly one succeeds — a Stat-then-MkdirAll claim lets several
// through the race window.
func TestClaimIDConcurrent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for round := 0; round < 50; round++ {
		id := fmt.Sprintf("race-%d", round)
		const claimants = 32
		results := make([]error, claimants)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < claimants; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				_, results[i] = ClaimID(id, "task")
			}(i)
		}
		close(start)
		wg.Wait()
		won := 0
		for _, err := range results {
			if err == nil {
				won++
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d of %d concurrent claims succeeded, want exactly 1", round, won, claimants)
		}
	}
}

func TestSaveLoadList(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := Save(&Record{ID: "b-run", Mode: types.ModeExplore, Status: types.StatusDone, Created: 123.5, Rounds: 1}); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "a-run", Mode: types.ModeWrite, Created: 100.0}); err != nil {
		t.Fatal(err)
	}
	got, err := Load("b-run")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != types.StatusDone || got.Rounds != 1 || got.Created != 123.5 {
		t.Errorf("loaded: %+v", got)
	}
	if _, err := Load("nope"); err == nil {
		t.Error("load of a missing run should fail")
	}
	if _, err := os.Stat(filepath.Join(runsDir(t), "b-run", "result.json.tmp")); !os.IsNotExist(err) {
		t.Errorf("tmp file left behind: %v", err)
	}
	list := List()
	if len(list) != 2 || list[0].ID != "a-run" || list[1].ID != "b-run" {
		t.Errorf("list: %v", list)
	}
}

// TestSaveUniqueTempFile is robustness B item 1: Save writes through a unique temp
// file in the run dir, so a stale result.json.tmp (here: a directory, as a killed or
// older baton could leave) cannot break the save, and no temp file is left behind.
func TestSaveUniqueTempFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := filepath.Join(runsDir(t), "run")
	if err := os.MkdirAll(filepath.Join(dir, "result.json.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "run", Mode: types.ModeExplore, Status: types.StatusDone, Created: 1}); err != nil {
		t.Fatalf("Save with a stale result.json.tmp in the way: %v", err)
	}
	got, err := Load("run")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != types.StatusDone {
		t.Errorf("loaded: %+v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "result.json.tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestSaveLoadHitTimeLimit is the round trip of a record that hit the time limit after
// reporting a status: the status and the limit are two separate fields, and the file
// writes the new form, not the old "<status>, hit the time limit" text.
func TestSaveLoadHitTimeLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := Save(&Record{ID: "limit", Mode: types.ModeExplore, Status: types.StatusDone, HitTimeLimit: true, Created: 1}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(runsDir(t), "limit", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"hit_time_limit": true`) || strings.Contains(string(data), "hit the time limit") {
		t.Errorf("written record is not the new form: %s", data)
	}
	got, err := Load("limit")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != types.StatusDone || !got.HitTimeLimit {
		t.Errorf("loaded: status %q hitTimeLimit %v", got.Status, got.HitTimeLimit)
	}
}

// TestLoadOldStatusText reads the records an older baton wrote, with the time limit in
// the status text: "<status>, hit the time limit" becomes that status with HitTimeLimit
// set, and "timed out" reads as StatusTimedOut.
func TestLoadOldStatusText(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for i, c := range []struct {
		status  string
		want    types.Status
		wantHit bool
	}{
		{"partial, hit the time limit", types.StatusPartial, true},
		{"done, hit the time limit", types.StatusDone, true},
		{"blocked, hit the time limit", types.StatusBlocked, true},
		{"timed out", types.StatusTimedOut, false},
		{"done", types.StatusDone, false},
	} {
		id := fmt.Sprintf("old-%d", i)
		dir := filepath.Join(runsDir(t), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		data := fmt.Sprintf(`{"id": %q, "mode": "explore", "status": %q}`, id, c.status)
		if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Load(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != c.want || got.HitTimeLimit != c.wantHit {
			t.Errorf("status %q: loaded status %q hitTimeLimit %v, want %q %v", c.status, got.Status, got.HitTimeLimit, c.want, c.wantHit)
		}
	}
}

// TestStatusText is the display form list and the printed result use: "<status>, hit
// the time limit" for a run that reported a status and then hit the limit, the status
// alone otherwise.
func TestStatusText(t *testing.T) {
	for _, c := range []struct {
		status types.Status
		hit    bool
		want   string
	}{
		{types.StatusDone, false, "done"},
		{types.StatusDone, true, "done, hit the time limit"},
		{types.StatusPartial, false, "partial"},
		{types.StatusPartial, true, "partial, hit the time limit"},
		{types.StatusBlocked, true, "blocked, hit the time limit"},
		{types.StatusFailed, false, "failed"},
		{types.StatusUnknown, false, "unknown"},
		{types.StatusTimedOut, false, "timed out"},
		{types.StatusFailed, true, "failed"}, // the suffix only follows a reported status
		{"", false, ""},
	} {
		if got := StatusText(c.status, c.hit); got != c.want {
			t.Errorf("StatusText(%q, %v) = %q, want %q", c.status, c.hit, got, c.want)
		}
	}
}

// TestListSortsByCreated is fix 7: ids are MMDD-… and do not sort across a year
// boundary, so the list is ordered by Created (then id), not by id. Here the id order
// and the creation order disagree on purpose.
func TestListSortsByCreated(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// "1231-…" (Dec 31) was created before "0101-…" (Jan 1 of the next year), but the
	// id strings sort the other way
	if err := Save(&Record{ID: "0101-000000-z", Mode: types.ModeExplore, Created: 200}); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "1231-235959-a", Mode: types.ModeExplore, Created: 100}); err != nil {
		t.Fatal(err)
	}
	list := List()
	if len(list) != 2 || list[0].ID != "1231-235959-a" || list[1].ID != "0101-000000-z" {
		t.Errorf("list order: %v", list)
	}
}

func TestPrune(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	old := time.Now().Add(-15 * 24 * time.Hour)
	oldSecs := float64(old.Unix())
	// an interrupted run: no result.json, dir mtime over a day old → pruned
	interrupted := filepath.Join(runsDir(t), "interrupted")
	if err := os.MkdirAll(interrupted, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(interrupted, old, old); err != nil {
		t.Fatal(err)
	}
	// an old finished explore run → pruned; a recent one → kept
	if err := Save(&Record{ID: "old", Mode: types.ModeExplore, Created: oldSecs}); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "new", Mode: types.ModeExplore, Created: float64(time.Now().Unix())}); err != nil {
		t.Fatal(err)
	}
	// an old write run whose worktree still exists → kept; one whose worktree is gone → pruned
	wt := filepath.Join(state, "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "oldwrite", Mode: types.ModeWrite, Created: oldSecs, Worktree: wt}); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Record{ID: "oldgone", Mode: types.ModeWrite, Created: oldSecs, Worktree: filepath.Join(state, "gone")}); err != nil {
		t.Fatal(err)
	}
	Prune()
	for _, id := range []string{"interrupted", "old", "oldgone"} {
		if _, err := os.Stat(filepath.Join(runsDir(t), id)); !os.IsNotExist(err) {
			t.Errorf("%s should be pruned", id)
		}
	}
	for _, id := range []string{"new", "oldwrite"} {
		if _, err := os.Stat(filepath.Join(runsDir(t), id)); err != nil {
			t.Errorf("%s should be kept: %v", id, err)
		}
	}
}

// gitRun runs git in dir, failing the test on a non-zero exit.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// TestPruneDeletesBranch is robustness C1 item 3: when Prune forgets a write run whose
// repo still exists, it deletes the run's branch there too; a branch already gone (or a
// repo already gone) is not an error.
func TestPruneDeletesBranch(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	oldSecs := float64(time.Now().Add(-15 * 24 * time.Hour).Unix())
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", "a.txt")
	gitRun(t, repo, "-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "add a")
	gitRun(t, repo, "branch", "baton/mistral/oldwrite")
	gone := filepath.Join(state, "gone")
	// an old write run whose worktree is gone and whose repo still exists: forgotten,
	// and its branch deleted
	if err := Save(&Record{ID: "oldwrite", Mode: types.ModeWrite, Created: oldSecs, Repo: repo, Branch: "baton/mistral/oldwrite", Worktree: gone}); err != nil {
		t.Fatal(err)
	}
	// an old write run whose branch is already gone: still forgotten, no error
	if err := Save(&Record{ID: "oldnobranch", Mode: types.ModeWrite, Created: oldSecs, Repo: repo, Branch: "baton/mistral/gone", Worktree: gone}); err != nil {
		t.Fatal(err)
	}
	// an old write run whose repo is gone: forgotten, no error
	if err := Save(&Record{ID: "oldgonerepo", Mode: types.ModeWrite, Created: oldSecs, Repo: filepath.Join(state, "gone-repo"), Branch: "baton/mistral/x", Worktree: gone}); err != nil {
		t.Fatal(err)
	}
	// an old write run cleaned with --keep-branch: forgotten, but its branch is the
	// user's now and stays
	gitRun(t, repo, "branch", "baton/mistral/kept")
	if err := Save(&Record{ID: "oldkept", Mode: types.ModeWrite, Created: oldSecs, Repo: repo, Branch: "baton/mistral/kept", Worktree: gone, Cleaned: "worktree"}); err != nil {
		t.Fatal(err)
	}
	Prune()
	for _, id := range []string{"oldwrite", "oldnobranch", "oldgonerepo", "oldkept"} {
		if _, err := os.Stat(filepath.Join(runsDir(t), id)); !os.IsNotExist(err) {
			t.Errorf("%s should be pruned", id)
		}
	}
	if out := strings.TrimSpace(gitRun(t, repo, "branch", "--list", "baton/*")); out != "baton/mistral/kept" {
		t.Errorf("branches left: %q, want only the kept one", out)
	}
}

// TestLockRun is robustness C1 item 1's lock primitive: LockRun holds runs/<id>/lock
// exclusively, fails at once when another holder has it, and gives Load's error for a
// run that does not exist.
func TestLockRun(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if _, err := ClaimID("run1", "task"); err != nil {
		t.Fatal(err)
	}
	l1, err := LockRun("run1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockRun("run1"); err == nil || !strings.Contains(err.Error(), "run run1 is busy (another baton command is using it)") {
		t.Errorf("second holder: %v", err)
	}
	l1.Release()
	l2, err := LockRun("run1")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	l2.Release()
	if _, err := LockRun("nope"); err == nil || !strings.Contains(err.Error(), `no run "nope"`) {
		t.Errorf("unknown run: %v", err)
	}
	if _, err := LockRun("a/b"); err == nil || !strings.Contains(err.Error(), `no run "a/b"`) {
		t.Errorf("invalid id: %v", err)
	}
}

func TestSlotLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s1, err := Acquire("mistral", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := trySlot("mistral", 1); err != nil || s != nil {
		t.Errorf("second attempt while held: slot %v, err %v", s, err)
	}
	s1.Release()
	s2, err := trySlot("mistral", 1)
	if err != nil || s2 == nil {
		t.Fatalf("after release: slot %v, err %v", s2, err)
	}
	s2.Release()
	// parallel=2: two holders fit, a third does not
	a, err := Acquire("w", 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Acquire("w", 2)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := trySlot("w", 2); err != nil || s != nil {
		t.Errorf("third of two: %v %v", s, err)
	}
	a.Release()
	b.Release()
}
