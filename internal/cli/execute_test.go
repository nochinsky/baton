package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// setupDirect points the state and home dirs at temp dirs and replaces the sandbox
// with a pass-through, for tests that call runWorker directly.
func setupDirect(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	old := sandboxCommand
	sandboxCommand = func(workdir string, rw []string, needs adapter.Needs, argv []string) ([]string, []string, func(), error) {
		env := os.Environ()
		for k, v := range needs.Env {
			env = append(env, k+"="+v)
		}
		return argv, env, func() {}, nil
	}
	t.Cleanup(func() { sandboxCommand = old })
}

// directRequest builds a runRequest for a direct runWorker call, with a fresh claimed
// run id.
func directRequest(t *testing.T, worker config.Worker, ad adapter.Adapter) runRequest {
	t.Helper()
	id, err := run.ClaimID("", "task")
	if err != nil {
		t.Fatal(err)
	}
	return runRequest{
		res:     &run.Record{ID: id, Mode: types.ModeExplore, Worker: worker.Name},
		worker:  worker,
		adapter: ad,
		prompt:  "task\n",
		workdir: t.TempDir(),
		mode:    types.ModeExplore,
	}
}

// TestSlotReleasedOnEarlyReturn is milestone 4a fix 1: the attempt releases the
// parallel slot with defer right after Acquire, so an early return (here: the worker's
// command does not exist — an exec error, not an exit code) does not keep the slot
// held. A later run of the same worker in the same process would otherwise wait out
// the 30-minute slot timeout.
func TestSlotReleasedOnEarlyReturn(t *testing.T) {
	setupDirect(t)
	ad, err := adapter.For("vibe")
	if err != nil {
		t.Fatal(err)
	}
	worker := config.Worker{Name: "mistral", CLI: "vibe", Parallel: 1, Command: filepath.Join(t.TempDir(), "no-such-vibe")}
	if _, err := runWorker(directRequest(t, worker, ad)); err == nil {
		t.Fatal("expected the exec error")
	}
	// the same worker with a working command runs at once, not after a slot wait
	worker.Command = fakeCLICommand(t, "vibe")
	req := directRequest(t, worker, ad)
	done := make(chan error, 1)
	go func() { _, err := runWorker(req); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second run: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the second run waited for a slot the first run never released")
	}
}

// TestSecondsExcludeSlotWait is milestone 4a fix 2: res.Seconds counts the attempts'
// running time from after the slot was acquired, not the time spent waiting for a slot.
func TestSecondsExcludeSlotWait(t *testing.T) {
	setupDirect(t)
	ad, err := adapter.For("vibe")
	if err != nil {
		t.Fatal(err)
	}
	worker := config.Worker{Name: "mistral", CLI: "vibe", Parallel: 1, Command: fakeCLICommand(t, "vibe")}
	// hold the worker's only slot for a few seconds, as a busy worker would
	held, err := run.Acquire("mistral", 1)
	if err != nil {
		t.Fatal(err)
	}
	req := directRequest(t, worker, ad)
	done := make(chan error, 1)
	go func() { _, err := runWorker(req); done <- err }()
	time.Sleep(2 * time.Second) // the run queues for the slot
	held.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the run never acquired the released slot")
	}
	if req.res.Seconds > 2 {
		t.Errorf("seconds %d includes the time waiting for the slot", req.res.Seconds)
	}
}

// stopWith makes the next worker run's stop-signal channel available to the test, which
// sends a signal on it as the OS would on Ctrl-C or a kill.
func stopWith(t *testing.T) <-chan chan<- os.Signal {
	t.Helper()
	got := make(chan chan<- os.Signal, 4)
	old := notifyStop
	notifyStop = func(c chan<- os.Signal) { got <- c }
	t.Cleanup(func() { notifyStop = old })
	return got
}

// waitFile waits up to 30 seconds for path to exist.
func waitFile(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 600; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// TestInterruptedWriteKeepsEdits: a signal while a write run's worker works (the
// lead's shell tool timing out, Ctrl-C) stops the worker, and baton still records the
// round as failed with a note and commits the edits so far, so --continue can go on.
func TestInterruptedWriteKeepsEdits(t *testing.T) {
	state := setup(t)
	repo := newRepo(t)
	hang := filepath.Join(t.TempDir(), "hanging")
	t.Setenv("BATON_FAKE_HANG", hang)
	stop := stopWith(t)
	task := filepath.Join(t.TempDir(), "SPEC.md")
	writeFile(t, task, "# Half a job\nDo it.\n")
	type mainResult struct {
		stdout, stderr string
		code           int
	}
	done := make(chan mainResult, 1)
	go func() {
		o, e, c := runMain(t, "write", "--task", task, "--repo", repo)
		done <- mainResult{o, e, c}
	}()
	c := <-stop
	waitFile(t, hang)
	c <- syscall.SIGTERM
	var r mainResult
	select {
	case r = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("baton did not stop the worker")
	}
	if r.code == 0 || !strings.Contains(r.stderr, "interrupted: baton got terminated") {
		t.Fatalf("code %d, stderr:\n%s", r.code, r.stderr)
	}
	id := runID(t, state)
	res := loadResult(t, state, id)
	if res["status"] != "failed" || !strings.Contains(res["error"].(string), "baton write --continue "+id) {
		t.Errorf("record: %v", res)
	}
	branch, _ := res["branch"].(string)
	if files := gitCmd(t, repo, "show", "--name-only", "--format=", branch); !strings.Contains(files, "half-work.txt") {
		t.Errorf("the half-done edit is not committed on %s: %q", branch, files)
	}
	// the round can be continued: the next round runs on the same worktree
	t.Setenv("BATON_FAKE_HANG", "")
	more := filepath.Join(t.TempDir(), "MORE.md")
	writeFile(t, more, "# Finish\nFinish it.\n")
	if _, stderr, code := runMain(t, "write", "--continue", id, "--task", more); code != 0 {
		t.Fatalf("continue: code %d, stderr %s", code, stderr)
	}
	if res := loadResult(t, state, id); res["status"] != "done" || res["error"] != nil {
		t.Errorf("after continue: %v", res)
	}
}

// TestInterruptedExploreFails: an interrupted read-only run is recorded as failed with
// the note, and the worker is not retried or failed over.
func TestInterruptedExploreFails(t *testing.T) {
	state := setup(t)
	logDir := t.TempDir()
	t.Setenv("BATON_FAKE_LOG", logDir)
	hang := filepath.Join(t.TempDir(), "hanging")
	t.Setenv("BATON_FAKE_HANG", hang)
	stop := stopWith(t)
	task := filepath.Join(t.TempDir(), "Q.md")
	writeFile(t, task, "# Question\nWhat?\n")
	done := make(chan int, 1)
	go func() { _, _, c := runMain(t, "explore", "--task", task, "--dir", t.TempDir()); done <- c }()
	c := <-stop
	waitFile(t, hang)
	c <- os.Interrupt
	select {
	case code := <-done:
		if code == 0 {
			t.Error("an interrupted explore exited 0")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("baton did not stop the worker")
	}
	res := loadResult(t, state, runID(t, state))
	if res["status"] != "failed" || !strings.Contains(res["error"].(string), "interrupted") {
		t.Errorf("record: %v", res)
	}
	if calls, _ := os.ReadFile(filepath.Join(logDir, "calls.log")); strings.Count(string(calls), "call") != 1 {
		t.Errorf("the worker ran %d times, want once", strings.Count(string(calls), "call"))
	}
}
