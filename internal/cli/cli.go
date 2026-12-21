// Package cli is baton's command line.
//
//	baton                            start the lead: your agent CLI, interactive, with the guide
//	baton [lead] --as WORKER [-- ARGS...]
//	                                the same, with a chosen worker; ARGS go to the lead's CLI
//	baton guide                      print the lead's guide, for a lead started by hand
//	baton guide setup                how the lead sets baton up (workers, lead, local models)
//	baton setup
//	baton explore --task SPEC.md [--to WORKER|auto] [--dir DIR] [--add-dir DIR]... [budget flags]
//	baton challenge --task PLAN.md [--dir DIR] [--to WORKER|auto] [budget flags]
//	baton write --task SPEC.md --repo REPO [--to WORKER|auto] [--base REF] [--review] [budget flags]
//	baton write --continue ID --task MORE.md [budget flags]
//	baton review ID [--by WORKER]
//	baton review --changes [--repo DIR] [--base REF] [--task NOTE.md] [--by WORKER]
//	baton show ID | diff ID | apply ID [--keep] | clean ID [--keep-branch] | list
//	baton watch [--once] [--interval S]   live view of running workers, for a second terminal
//	baton usage [--days N] [--worker NAME]   tokens, cost and runs per worker per day
//	baton workers
//	baton doctor [--probe]
//	baton help
//
// Every worker runs in a bubblewrap sandbox; see internal/sandbox. The lead is not
// sandboxed: it is the user's own session, and baton replaces itself with the CLI.
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/sandbox"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/version"
)

const usage = `usage: baton [command]

Hand work from one coding agent to another. A worker CLI runs each task in a bubblewrap
sandbox: read-only for explore, its own git worktree for write. Nothing reaches your
working copy until ` + "`baton apply`" + `.

commands:
  (no arguments)           start the lead: your agent CLI as an interactive session in this
                           terminal, already told it is the lead and how to use the workers;
                           baton replaces itself with the CLI (not sandboxed: your own session)
                           with no config yet, runs setup first
  [lead] --as WORKER [-- ARGS]
                           the same, with a worker chosen for this session (default: the
                           config's lead, else the first worker)
                           ARGS go to the lead's CLI, e.g. baton -- --resume
  guide                    print the lead's guide with the current workers table, for a lead
                           started by hand
  guide setup              how the lead sets baton up: workers, the lead, local models, two
                           example setups
  setup                    find your agent CLIs, check they work, ask which plans you pay for and who leads, write config.toml (without a terminal: one worker per CLI found, no questions)
  explore --task SPEC.md [--to WORKER|auto] [--dir DIR] [--add-dir DIR]... [budget flags]
      read-only research or triage; prints the worker's report
  challenge --task PLAN.md [--dir DIR] [--to WORKER|auto] [budget flags]
      a worker of another vendor pressure-tests a plan; read-only
  write --task SPEC.md --repo REPO [--to WORKER|auto] [--base REF] [--review] [--by WORKER] [budget flags]
      implement in an isolated git worktree + branch baton/<worker>/<id>
  write --continue ID --task MORE.md [--review] [--by WORKER] [budget flags]
      follow-up round in the same worktree, with the same worker
  review ID [--by WORKER]
      give a write run's task and diff to a second worker, read-only; prints its verdict
  review --changes [--repo DIR] [--base REF] [--task NOTE.md] [--by WORKER]
      another vendor's worker reviews your own uncommitted changes, read-only; prints its verdict
  show ID                  result, report and diffstat
  diff ID                  the worker's full diff
  apply ID [--keep]        apply the diff to the working copy, unstaged
  clean ID [--keep-branch] remove the worktree (and the branch)
  list                     recent runs
  watch [--once] [--interval S]    live view of running workers (a second terminal)
  usage [--days N] [--worker NAME]
                       tokens, cost and runs per worker per day; a record holds only the
                       final attempt's usage (a transient retry's first attempt is not
                       counted)
  workers                  one line per worker: name, cli, model, tier, parallel, args, cooling
  doctor [--probe]         check the config, git, bwrap and each worker's CLI;
                           --probe also runs a tiny real task on every worker
  help                     show this usage

budget flags: --id ID --max-turns N --max-tokens N --time-limit SECONDS --model M --thinking L

options:
  --version      show the version
`

// sandboxCommand builds the sandboxed command for a worker run. Tests replace it with a
// pass-through; nothing outside tests may skip the sandbox.
var sandboxCommand = sandbox.Command

// Main runs the command line and returns the exit code.
func Main(args []string) int {
	// `baton --as WORKER` is `baton lead --as WORKER`: the lead is what plain baton starts.
	if len(args) > 0 && (args[0] == "--as" || strings.HasPrefix(args[0], "--as=") || args[0] == "-as" || strings.HasPrefix(args[0], "-as=")) {
		args = append([]string{"lead"}, args...)
	}
	// `baton -- ARGS` is `baton lead -- ARGS`: everything after `--` goes to the lead's
	// CLI. Rewriting it here keeps the global flag parse from eating a leading `--`.
	if len(args) > 0 && args[0] == "--" {
		args = append([]string{"lead"}, args...)
	}
	global := flag.NewFlagSet("baton", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	showVersion := global.Bool("version", false, "")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(usage)
			return 0
		}
		fmt.Fprintf(os.Stderr, "baton: %v\n\n%s", err, usage)
		return 2
	}
	if *showVersion {
		fmt.Println("baton " + version.Version)
		return 0
	}
	rest := global.Args()
	// No arguments starts the lead; `baton help` (or -h/--help) prints the usage.
	cmd := "lead"
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}
	if cmd == "help" {
		fmt.Print(usage)
		return 0
	}
	// doctor and setup load the config themselves: for doctor a broken config is a
	// failed check it prints, not a dead command; setup reports the load error and
	// lists what it would add, without overwriting the file.
	var cfg config.Config
	var err error
	if cmd != "doctor" && cmd != "setup" {
		if cmd == "lead" {
			// The lead with no config file yet: run setup first when a person is at
			// the terminal, else say to run it. Every other command keeps
			// config.Load's default worker with no file.
			if path, perr := config.Path(); perr == nil {
				if _, serr := os.Stat(path); os.IsNotExist(serr) {
					if !stdinIsTerminal() {
						fmt.Fprintf(os.Stderr, "baton: no config yet: run baton setup first\n")
						return 1
					}
					fmt.Println("No baton config yet; setting up first.")
					if err := cmdSetup(nil); err != nil {
						fmt.Fprintf(os.Stderr, "baton: %v\n", err)
						return 1
					}
				}
			}
		}
		cfg, err = config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "baton: %v\n", err)
			return 1
		}
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "baton: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "baton: %v\n", err)
		return 1
	}
	run.Prune()
	switch cmd {
	case "lead":
		err = cmdLead(cfg, rest)
	case "guide":
		err = cmdGuide(cfg, rest)
	case "explore":
		err = cmdExplore(cfg, rest)
	case "challenge":
		err = cmdChallenge(cfg, rest)
	case "write":
		err = cmdWrite(cfg, rest)
	case "review":
		err = cmdReview(cfg, rest)
	case "show":
		err = cmdShow(rest)
	case "diff":
		err = cmdDiff(rest)
	case "apply":
		err = cmdApply(rest)
	case "clean":
		err = cmdClean(rest)
	case "list":
		err = cmdList(rest)
	case "watch":
		err = cmdWatch(rest)
	case "usage":
		err = cmdUsage(rest)
	case "workers":
		err = cmdWorkers(cfg, rest)
	case "setup":
		err = cmdSetup(rest)
	case "doctor":
		err = cmdDoctor(rest)
	default:
		fmt.Fprintf(os.Stderr, "baton: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errHelp):
		fmt.Print(usage)
		return 0
	case errors.Is(err, errChecksFailed):
		return 1
	case errors.As(err, &ue):
		fmt.Fprintf(os.Stderr, "baton: %s\n\n%s", ue.msg, usage)
		return 2
	default:
		fmt.Fprintf(os.Stderr, "baton: %v\n", err)
		return 1
	}
}

// usageError is a command-line usage problem: Main prints it with the usage text, exit 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// errHelp is returned when -h/--help was passed: Main prints the usage text, exit 0.
var errHelp = errors.New("help requested")

// flags parses a command's flags; problems are usage errors.
func flags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return errHelp
		}
		return usageError{err.Error()}
	}
	return nil
}

// splitArgs splits a command's args into the flag args and the positional ones.
// flag.Parse stops at the first positional and baton takes the ID on either side of the
// flags, so the args are split first; a flag that takes a value keeps its value with it
// on the flag side.
func splitArgs(fs *flag.FlagSet, args []string) ([]string, []string) {
	var flagArgs, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		flagArgs = append(flagArgs, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue // --flag=value carries its own value
		}
		f := fs.Lookup(name)
		if f == nil {
			continue // an unknown flag: flags() reports it
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		// a value flag: the next arg is its value, even when it looks positional
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, positional
}

// parseID parses a command's flags and its single positional run ID.
func parseID(fs *flag.FlagSet, args []string) (string, error) {
	flagArgs, positional := splitArgs(fs, args)
	if err := flags(fs, flagArgs); err != nil {
		return "", err
	}
	if len(positional) != 1 {
		return "", usageError{fmt.Sprintf("%s needs one run ID", fs.Name())}
	}
	return positional[0], nil
}

// pickWorker returns the --to worker, or the first configured one. --to auto routes by
// tier (routeAuto) and holds the picked worker's slot, which the caller releases when
// the run returns; dir is the write run's repo or the read-only run's workdir, which
// routeAuto checks opt-outs against. An explicit --to on a cooling worker still
// runs (explicit means explicit), with a note on stderr first; so does the default.
func pickWorker(cfg config.Config, to, dir string) (config.Worker, *run.Slot, error) {
	if to == "auto" {
		return routeAuto(cfg, dir, nil)
	}
	if to == "" {
		warnCooling(cfg.Workers[0].Name)
		return cfg.Workers[0], nil, nil
	}
	w, err := findWorker(cfg, to)
	if err != nil {
		return config.Worker{}, nil, err
	}
	warnCooling(w.Name)
	return w, nil, nil
}

func findWorker(cfg config.Config, name string) (config.Worker, error) {
	for _, w := range cfg.Workers {
		if w.Name == name {
			return w, nil
		}
	}
	return config.Worker{}, fmt.Errorf("unknown worker %q (see `baton workers`)", name)
}

// now is the time as float64 seconds, as vibe-task's time.time() recorded it.
func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// coolTime formats a cooldown's end (unix seconds) as a local wall-clock time, as the
// cooldown notes print it.
func coolTime(until float64) string {
	return coolTimeAt(until, time.Now())
}

// coolTimeAt is coolTime relative to now: the time alone on now's day, the weekday and
// date too on any other (a cooldown lasts up to 7 days).
func coolTimeAt(until float64, now time.Time) string {
	t := time.Unix(int64(until), 0).Local()
	n := now.Local()
	if t.Year() == n.Year() && t.YearDay() == n.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Mon Jan 2 15:04")
}

// warnCooling prints the stderr note when name is cooling down; an explicit or default
// pick still runs (explicit means explicit; the default is what the user configured).
func warnCooling(name string) {
	if until, reason, ok := run.Cooldown(name); ok {
		fmt.Fprintf(os.Stderr, "baton: %s is cooling down until %s (%s); running it anyway\n", name, coolTime(until), reason)
	}
}

// spentNote is the prefix a spent run's error gets: what happened and until when the
// worker cools down, then the CLI's own text.
func spentNote(worker, spent string, until float64) string {
	what := "hit its quota"
	if spent == types.SpentRate {
		what = "is rate limited"
	}
	return fmt.Sprintf("%s %s (cooling down until %s): ", worker, what, coolTime(until))
}

// reportPrint is how much of the report each mode prints before truncating.
var reportPrint = map[types.Mode]int{types.ModeExplore: 24000, types.ModeWrite: 8000, types.ModeReview: 24000}

// printRecord prints the run's record as JSON: the fields print_result didn't print
// are cleared on a copy of the record, omitempty leaves out everything else that is
// unset, and the status prints as list shows it ("<status>, hit the time limit" etc.
// for a run that hit a limit after reporting a status).
func printRecord(res *run.Record) {
	v := *res
	v.Dir = ""
	v.Base = ""
	v.Title = ""
	v.Linked = nil
	v.Rounds = 0
	v.Created = 0
	v.Exit = 0
	if v.Limit != "" {
		v.Status = types.Status(run.StatusText(v.Status, v.Limit))
		v.Limit = ""
	}
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "baton: could not print the result: %v\n", err)
	} else {
		fmt.Println(string(data))
	}
}

// printResult prints the run's result as JSON, then the report, as vibe-task's
// print_result did.
func printResult(res *run.Record, report string) {
	printRecord(res)
	fmt.Printf("\n--- %s's report ---\n", res.Worker)
	runes := []rune(report)
	if limit := reportPrint[res.Mode]; len(runes) <= limit {
		fmt.Println(report)
	} else {
		fmt.Println(string(runes[:limit]) + fmt.Sprintf("\n[...truncated; full report: %s]", res.Report))
	}
}
