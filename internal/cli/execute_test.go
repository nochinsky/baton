package cli

import (
	"os"
	"path/filepath"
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
