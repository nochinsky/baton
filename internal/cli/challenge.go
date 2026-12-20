package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
	"github.com/nochinsky/baton/internal/worktree"
)

// challengePreamble is the prompt a challenge run's worker gets; the plan follows it.
// {dir} is replaced with the working directory.
const challengePreamble = `You are a critic for another AI agent (the coordinator), pressure-testing the plan below before
it commits to it. You are running headless: nobody can answer questions. Read the code, configs
or documents the plan concerns (under {dir}) before judging: critique what exists, not what you
imagine. You may not change any file.

1. Restate the plan in one or two sentences.
2. List its load-bearing assumptions, and for each, how likely it is to break.
3. Pre-mortem: it is six months later and the plan failed. Give the most plausible reasons,
   ranked by likelihood times impact.
4. Blind spots: alternatives not considered (including doing nothing), second-order effects
   (maintenance, cost, security, dependencies), how reversible it is.
5. For each serious risk, the cheapest check that would confirm or kill it.

Calibrate: don't invent objections to look thorough; if the plan is sound, say so and keep it
short. Be direct. Separate what you verified from what you infer.

End with these lines:
VERDICT: proceed | proceed with changes | rethink
STATUS: done
`

// challengeVerdictRE matches a report's VERDICT line, as the challenge preamble asks
// for: VERDICT: proceed, VERDICT: proceed with changes or VERDICT: rethink,
// case-insensitive, optionally in bold markers, like the review's verdictRE. The value
// must be whole — only bold markers, an optional final period and whitespace may follow
// it before the end of the line — so "VERDICT: proceed with changes" parses as proceed
// with changes, not proceed, and "VERDICT: proceeding" does not parse at all.
var challengeVerdictRE = regexp.MustCompile(`(?im)^\s*\**VERDICT:?\**:?\s*\**\s*(proceed with changes|proceed|rethink)\**\.?\s*$`)

// parseChallengeVerdict returns the verdict named in the report's last VERDICT line,
// lower-cased; "" when there is none. It is printed as text only: a challenge record
// has no verdict field.
func parseChallengeVerdict(report string) string {
	m := challengeVerdictRE.FindAllStringSubmatch(report, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.ToLower(m[len(m)-1][1])
}

// cmdChallenge pressure-tests a plan, design or decision with a worker of another
// vendor, read-only exactly like explore.
func cmdChallenge(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("baton challenge", flag.ContinueOnError)
	var b budget
	b.bind(fs)
	dirFlag := fs.String("dir", "", "working directory (default: current)")
	var addDirs []string
	fs.Func("add-dir", "extra readable directory (repeatable)", func(s string) error {
		addDirs = append(addDirs, s)
		return nil
	})
	if err := flags(fs, args); err != nil {
		return err
	}
	if b.task == "" {
		return usageError{"challenge needs --task PLAN.md"}
	}
	task, err := os.ReadFile(b.task)
	if err != nil {
		return err
	}
	workdir, err := resolvePath(*dirFlag)
	if err != nil {
		return err
	}
	if info, err := os.Stat(workdir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a directory", workdir)
	}
	// The critic is a worker whose cli differs from the lead's — a different vendor
	// sees different things; --to overrides.
	lead := cfg.LeadWorker()
	w, err := pickReviewer(cfg, lead.Name, lead.CLI, b.to)
	if err != nil {
		return err
	}
	if worktree.OptedOut(workdir, w.Name) {
		return fmt.Errorf("%s opted out of %s (git config baton.%s false)", workdir, w.Name, w.Name)
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return err
	}
	id, err := run.ClaimID(b.id, string(task))
	if err != nil {
		return err
	}
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeExplore,
		Worker:  w.Name,
		Dir:     workdir,
		Title:   "challenge: " + run.FirstLine(string(task)),
		Created: now(),
	}
	// As for explore: the record exists from the moment the id is claimed, with no
	// status yet, so a challenge that is still going is never pruned.
	if err := run.Save(res); err != nil {
		return err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), task, 0o644); err != nil {
		return err
	}
	var resolved []string
	for _, d := range addDirs {
		abs, err := resolvePath(d)
		if err != nil {
			return err
		}
		resolved = append(resolved, abs)
	}
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad,
		prompt:  strings.ReplaceAll(challengePreamble, "{dir}", workdir) + string(task),
		workdir: workdir,
		mode:    types.ModeExplore,
		budget:  b,
		addDirs: resolved,
	})
	if err != nil {
		return failRun(res, err)
	}
	if err := run.Save(res); err != nil {
		return err
	}
	printResult(res, report)
	if v := parseChallengeVerdict(report); v != "" {
		fmt.Printf("\n--- verdict: %s ---\n", v)
	}
	return nil
}
