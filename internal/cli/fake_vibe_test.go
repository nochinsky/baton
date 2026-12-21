package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func init() { fakeCLIs["vibe"] = func() int { return fakeVibe(os.Args[1:]) } }

// fakeVibe plays the vibe CLI: it reads --prompt-file, --workdir and --output-dir, writes
// an export.json into the output dir, prints a report ending in a STATUS line, and in
// write mode (the prompt says "You are a worker agent") appends a line to fake-work.txt
// in the workdir. BATON_FAKE_SLEEP sleeps before printing, BATON_FAKE_SLEEP_AFTER after;
// BATON_FAKE_TRANSIENT fails the attempt whose output dir is not the "-retry" one with
// the OS keyring timeout on stderr. BATON_FAKE_OUTCOME adds an "outcome" field to the
// export (time_limit, token_limit, turn_limit, ...), as vibe writes for a run that hit
// one of its limits. BATON_FAKE_STDERR fails the run at once with that text on stderr
// (and exit 1), as a real CLI's account limit would print. BATON_FAKE_HANG names a file:
// in write mode the fake writes half its work, creates that file and then hangs until
// it is killed. BATON_FAKE_TRANSIENT_HANG prints the keyring timeout to stderr and then
// hangs, as a worker that both failed transiently and outlived its time limit.
// BATON_FAKE_KEYRING adds the keyring timeout to the stderr of a BATON_FAKE_EXIT run.
func fakeVibe(args []string) int {
	var promptFile, workdir, outputDir string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--prompt-file":
			if i+1 < len(args) {
				i++
				promptFile = args[i]
			}
		case "--workdir":
			if i+1 < len(args) {
				i++
				workdir = args[i]
			}
		case "--output-dir":
			if i+1 < len(args) {
				i++
				outputDir = args[i]
			}
		}
	}
	prompt, _ := os.ReadFile(promptFile)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
		if f, err := os.OpenFile(filepath.Join(log, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString("call\n")
			f.Close()
		}
	}
	if os.Getenv("BATON_FAKE_TRANSIENT_HANG") != "" {
		fmt.Fprintln(os.Stderr, "Can't read your Mistral sign-in from the credential store (The OS keyring has not answered for OIDC credentials)")
		time.Sleep(30 * time.Second)
		return 1
	}
	if hang := os.Getenv("BATON_FAKE_HANG"); hang != "" {
		if workdir != "" {
			os.WriteFile(filepath.Join(workdir, "half-work.txt"), []byte("half done\n"), 0o644)
		}
		os.WriteFile(hang, []byte("hanging\n"), 0o644)
		time.Sleep(time.Minute)
		return 0
	}
	if s := os.Getenv("BATON_FAKE_SLEEP"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			time.Sleep(time.Duration(n) * time.Second)
		}
	}
	if os.Getenv("BATON_FAKE_TRANSIENT") != "" && !strings.HasSuffix(outputDir, "-retry") {
		fmt.Fprintln(os.Stderr, "Can't read your Mistral sign-in from the credential store (The OS keyring has not answered for OIDC credentials)")
		return 1
	}
	if s := os.Getenv("BATON_FAKE_STDERR"); s != "" {
		fmt.Fprintln(os.Stderr, s)
		return 1
	}
	if outputDir != "" {
		os.MkdirAll(outputDir, 0o755)
		export := map[string]any{
			"usage":       map[string]any{"input_tokens": 10, "cached_input_tokens": 2, "output_tokens": 5},
			"stop_reason": "end_turn",
		}
		if os.Getenv("BATON_FAKE_USAGE_NULL") != "" {
			export["usage"] = nil
		}
		if o := os.Getenv("BATON_FAKE_OUTCOME"); o != "" {
			export["outcome"] = o
		}
		data, _ := json.Marshal(export)
		os.WriteFile(filepath.Join(outputDir, "export.json"), data, 0o644)
	}
	if strings.Contains(string(prompt), "You are a worker agent") && workdir != "" {
		if f, err := os.OpenFile(filepath.Join(workdir, "fake-work.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString("written by the fake worker\n")
			f.Close()
		}
		if os.Getenv("BATON_FAKE_BREAK_GIT") != "" {
			// a worker that tampers with its worktree's .git: the commit must refuse
			os.WriteFile(filepath.Join(workdir, ".git"), []byte("gitdir: /elsewhere\n"), 0o644)
		}
	}
	fmt.Println("fake report: investigated the code")
	fmt.Println("fake report: found nothing surprising")
	switch s := os.Getenv("BATON_FAKE_STATUS"); s {
	case "":
		fmt.Println("STATUS: done")
	case "none":
		// no STATUS line
	default:
		fmt.Println(s)
	}
	code := 0
	if s := os.Getenv("BATON_FAKE_EXIT"); s != "" {
		code, _ = strconv.Atoi(s)
	}
	if code != 0 {
		if os.Getenv("BATON_FAKE_KEYRING") != "" {
			fmt.Fprintln(os.Stderr, "The OS keyring has not answered for OIDC credentials")
		}
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(os.Stderr, "fake error line %d\n", i)
		}
	}
	if s := os.Getenv("BATON_FAKE_SLEEP_AFTER"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			time.Sleep(time.Duration(n) * time.Second)
		}
	}
	return code
}
