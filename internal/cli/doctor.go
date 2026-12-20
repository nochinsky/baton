package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
)

// errChecksFailed is returned when a doctor check failed: Main exits 1 without printing
// more, the failed lines are already on stdout.
var errChecksFailed = errors.New("some checks failed")

// doctorTimeout is how long a worker's `<cli> --version` may take.
const doctorTimeout = 10 * time.Second

// cmdDoctor checks that baton can run: the config loads, git and bwrap are on PATH, and
// each worker's CLI binary is found and answers --version within 10s. It prints one line
// per check and exits 1 if any failed. It makes no model calls.
func cmdDoctor(args []string) error {
	if len(args) > 0 {
		return usageError{"doctor takes no arguments"}
	}
	failed := false
	line := func(ok bool, msg string) {
		if ok {
			fmt.Printf("ok   %s\n", msg)
		} else {
			fmt.Printf("FAIL %s\n", msg)
			failed = true
		}
	}
	cfg, cfgerr := config.Load()
	if cfgerr != nil {
		line(false, "config: "+cfgerr.Error())
	} else {
		path := "no config file, defaults"
		if dir, err := config.Dir(); err == nil {
			path = filepath.Join(dir, "config.toml")
			if _, err := os.Stat(path); err != nil {
				path = "no config file, defaults"
			}
		}
		line(true, fmt.Sprintf("config: %s (%d workers)", path, len(cfg.Workers)))
	}
	for _, tool := range []string{"git", "bwrap"} {
		if path, err := exec.LookPath(tool); err != nil {
			line(false, fmt.Sprintf("%s: not found on PATH", tool))
		} else {
			line(true, fmt.Sprintf("%s: %s", tool, path))
		}
	}
	if cfgerr == nil {
		for _, w := range cfg.Workers {
			doctorWorker(line, w)
		}
	}
	if failed {
		return errChecksFailed
	}
	return nil
}

// doctorWorker checks one worker's CLI: the binary (the worker's command, else the
// adapter's name on PATH) is found and --version exits 0 within doctorTimeout, whose
// first line is printed.
func doctorWorker(line func(bool, string), w config.Worker) {
	a, err := adapter.For(w.CLI)
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %v", w.Name, err))
		return
	}
	binary := w.Command
	if binary == "" {
		binary = a.Name()
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %q not found or not executable", w.Name, binary))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if ctx.Err() != nil {
		line(false, fmt.Sprintf("worker %s: %s --version timed out after %s", w.Name, path, doctorTimeout))
		return
	}
	if err != nil {
		line(false, fmt.Sprintf("worker %s: %s --version: %v", w.Name, path, err))
		return
	}
	first, _, _ := strings.Cut(string(out), "\n")
	line(true, fmt.Sprintf("worker %s: %s --version: %s", w.Name, path, strings.TrimSpace(first)))
}
