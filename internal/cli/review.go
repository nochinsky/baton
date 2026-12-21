package cli

import (
	"bytes"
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

// reviewPreamble is the prompt a review run's worker gets; the author's task and the
// diff follow it.
const reviewPreamble = `You are reviewing a change another AI coding agent made for the task below. Act as an independent, skeptical reviewer. You are running headless: nobody can answer questions.
- Do the work yourself in this session: don't hand it to another agent CLI (baton, or a skill or script that starts one), even if your usual instructions say to.
- Read the changed files and the code around them before judging; search the repo (grep, git log) for callers and related tests. Do not rely on the diff alone.
- You may run quick checks (the existing test suite, a one-off command) when it strengthens a finding. The file system is read-only: do not try to modify, create or delete files, and do not install anything.
- Report only real problems: bugs, wrong logic, unhandled edge cases, security issues, broken error handling, concurrency issues, API misuse, missing or wrong tests, and mismatches with the task. No style nitpicks unless they hide a bug.
- For each finding give: severity (critical/major/minor), file:line, what is wrong, a concrete failure scenario, and a suggested fix.
- If you find nothing significant, say so plainly. Do not invent issues.
- The last line of your answer must be exactly one of:
VERDICT: ship
VERDICT: fix-first
VERDICT: rethink
Use ship when there is nothing above minor.
`

// secretRE matches paths that look like secrets; their diffs are left out of the review
// prompt. From the user's existing review hook.
var secretRE = regexp.MustCompile(`(?i)(^|/)(\.env(\..*)?|.*\.(pem|key|p12|pfx|keystore|jks)|id_(rsa|ed25519|ecdsa|dsa)(\.pub)?|\.netrc|\.npmrc|\.pypirc|credentials(\.\w+)?|.*secrets?(\.\w+)?)$`)

// maxInlineDiff is the largest diff, in bytes, inlined into the review prompt; a larger
// one is described and left for the reviewer to run in the worktree. Tests shrink it.
var maxInlineDiff = 150000

// verdictRE matches a report's VERDICT line, as the review preamble asks for: VERDICT:
// ship, VERDICT: fix-first (or fix first) or VERDICT: rethink, case-insensitive,
// optionally in bold markers, like the adapters' STATUS regexp. The value must be
// whole: only bold markers, an optional final period and whitespace may follow it
// before the end of the line, so "VERDICT: shipit" does not parse as ship while
// "VERDICT: ship." and "**VERDICT: ship**" do.
var verdictRE = regexp.MustCompile(`(?im)^\s*\**VERDICT:?\**:?\s*\**\s*(ship|fix-first|fix first|rethink)\**\.?\s*$`)

// parseVerdict returns the verdict named in the report's last VERDICT line, normalized
// to ship, fix-first or rethink; VerdictUnknown when there is none.
func parseVerdict(report string) types.Verdict {
	m := verdictRE.FindAllStringSubmatch(report, -1)
	if len(m) == 0 {
		return types.VerdictUnknown
	}
	// "fix first" and "fix-first" both name the fix-first verdict.
	return types.Verdict(strings.ReplaceAll(strings.ToLower(m[len(m)-1][1]), " ", "-"))
}

// pickReviewer chooses the review's worker. --by wins (naming the author's own worker is
// allowed but warned about on stderr); otherwise the first configured worker, in config
// order, whose cli differs from the author's worker's cli — a different vendor sees
// different things — then the first whose name differs from the author's. Cooling
// workers are skipped; when every candidate is cooling down, the first candidate is
// taken with the cooling warning rather than failing the review. authorCLI is "" when
// the author's worker is no longer configured, which skips the cli comparison.
func pickReviewer(cfg config.Config, authorName, authorCLI, by string) (config.Worker, error) {
	if by != "" {
		w, err := findWorker(cfg, by)
		if err != nil {
			return config.Worker{}, err
		}
		if w.Name == authorName {
			fmt.Fprintf(os.Stderr, "baton: warning: %s is the author's own worker; the review is not independent\n", by)
		}
		warnCooling(w.Name)
		return w, nil
	}
	// The candidates in preference order: a different cli first, then any other worker.
	var cands []config.Worker
	if authorCLI != "" {
		for _, w := range cfg.Workers {
			if w.CLI != authorCLI {
				cands = append(cands, w)
			}
		}
	}
	for _, w := range cfg.Workers {
		if w.Name != authorName && (authorCLI == "" || w.CLI == authorCLI) {
			cands = append(cands, w)
		}
	}
	if len(cands) == 0 {
		return config.Worker{}, fmt.Errorf("review needs a second worker")
	}
	for _, w := range cands {
		if _, _, ok := run.Cooldown(w.Name); !ok {
			return w, nil
		}
	}
	warnCooling(cands[0].Name)
	return cands[0], nil
}

// checkReviewer fails up front when --review has no possible reviewer (one worker
// only, and no --by), so the write doesn't run and get saved only to fail at the
// review afterwards. The reviewer is picked again when the review runs; the config
// doesn't change in between, so it is the same worker.
func checkReviewer(cfg config.Config, author config.Worker, review bool, by string) error {
	if !review {
		return nil
	}
	_, err := pickReviewer(cfg, author.Name, author.CLI, by)
	return err
}

// changeReview is a change a review prompt inlines: the diff, the changed-file list
// (rename detection off, so a rename shows as two paths), how to re-derive parts of the
// diff, and the sentence telling the reviewer how to see the change itself when it is
// too large to inline.
type changeReview struct {
	diff  []byte
	files []string
	// diffPaths returns the diff limited to the given paths; no paths means an empty
	// diff, not the whole diff.
	diffPaths func(paths []string) ([]byte, error)
	// renames returns the rename pairs (old, new), rename detection on.
	renames func() ([][2]string, error)
	// show tells the reviewer how to see the change where it runs, e.g. "run `git diff
	// A B` in C to read it".
	show string
}

// inlineChange writes the change's diff into b, with the secret filter and the size limit
// every review shares: files whose paths look like secrets — and both sides of a rename
// where either side matches — are left out and named; a filtered diff still over
// maxInlineDiff is not inlined (the prompt points at c.show, and names the files to
// leave alone).
func inlineChange(b *strings.Builder, c changeReview) error {
	// The secret filter comes first, so a diff too large to inline never sends the
	// reviewer to the unfiltered one.
	leaveOut := map[string]bool{}
	for _, f := range c.files {
		if secretRE.MatchString(f) {
			leaveOut[f] = true
		}
	}
	if len(leaveOut) > 0 {
		// A secret renamed to an innocent name (or the reverse) carries its whole
		// content under the other name: leave out both sides.
		renames, err := c.renames()
		if err != nil {
			return err
		}
		for _, r := range renames {
			if leaveOut[r[0]] || leaveOut[r[1]] || secretRE.MatchString(r[0]) || secretRE.MatchString(r[1]) {
				leaveOut[r[0]], leaveOut[r[1]] = true, true
			}
		}
	}
	var included, excluded []string
	for _, f := range c.files {
		if leaveOut[f] {
			excluded = append(excluded, f)
		} else {
			included = append(included, f)
		}
	}
	diff := c.diff
	if len(excluded) > 0 {
		filtered, err := c.diffPaths(included)
		if err != nil {
			return err
		}
		diff = filtered
	}
	if len(diff) > maxInlineDiff {
		fmt.Fprintf(b, "The diff is %d bytes, too large to inline here; %s.\n", len(diff), c.show)
		if len(excluded) > 0 {
			fmt.Fprintf(b, "Leave these files out of it: their paths look like secrets (or a secret was renamed to or from them). Don't open, diff or quote them: %s\n", strings.Join(excluded, ", "))
		}
		return nil
	}
	b.Write(diff)
	if len(excluded) > 0 {
		fmt.Fprintf(b, "\n\n[Left out of the diff above because the paths look like secrets (or a secret was renamed to or from them). Don't open, diff or quote them: %s]\n", strings.Join(excluded, ", "))
	}
	return nil
}

// buildReviewPrompt builds the review prompt: the preamble, the author's task (follow-ups
// included) and the diff start..commit.
func buildReviewPrompt(author *run.Record, task string) (string, error) {
	diff, err := worktree.Diff(author)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(reviewPreamble)
	fmt.Fprintf(&b, "\nThe task the author was given:\n\n%s\n", task)
	fmt.Fprintf(&b, "\nThe change to review, as `git diff %s %s` in %s:\n\n", author.Start, author.Commit, author.Worktree)
	if err := inlineChange(&b, changeReview{
		diff:  diff,
		files: author.Files,
		diffPaths: func(paths []string) ([]byte, error) {
			return worktree.DiffPaths(author, paths)
		},
		renames: func() ([][2]string, error) { return worktree.Renames(author) },
		show:    fmt.Sprintf("run `git diff %s %s` in %s to read it", author.Start, author.Commit, author.Worktree),
	}); err != nil {
		return "", err
	}
	return b.String(), nil
}

// buildChangesPrompt builds the review prompt for `review --changes`: the preamble, the
// note saying what the change is for (or that the purpose was not given, so the reviewer
// infers it from the diff), and the working tree's diff against base, filtered as
// buildReviewPrompt filters it. The reviewer runs in the repo itself, so the prompt
// names `git diff BASE` plus `git status` — for the new files git diff does not show —
// as the way to see the change.
func buildChangesPrompt(ch *worktree.Change, diff []byte, files []string, note string, hasNote bool) (string, error) {
	var b strings.Builder
	b.WriteString(reviewPreamble)
	if hasNote {
		fmt.Fprintf(&b, "\nThe note saying what the change is for:\n\n%s\n", note)
	} else {
		b.WriteString("\nThe purpose of the change was not given; infer it from the diff.\n")
	}
	fmt.Fprintf(&b, "\nThe change to review, as `git diff %s` plus `git status` (for new files) in %s:\n\n", ch.Base, ch.Repo)
	if err := inlineChange(&b, changeReview{
		diff:      diff,
		files:     files,
		diffPaths: ch.DiffPaths,
		renames:   ch.Renames,
		show:      fmt.Sprintf("run `git diff %s` and `git status` in %s to read it (`git status` lists the new files `git diff` does not show)", ch.Base, ch.Repo),
	}); err != nil {
		return "", err
	}
	return b.String(), nil
}

// runReview gives a write run's task and diff to a second worker, read-only exactly like
// explore, and records the verdict on the review run and on the author's record. It
// returns the review's record and report.
func runReview(cfg config.Config, author *run.Record, by string) (*run.Record, string, error) {
	switch {
	case author.Mode != types.ModeWrite:
		return nil, "", fmt.Errorf("run %s has mode %s; only a write run can be reviewed", author.ID, author.Mode)
	case author.Cleaned != "":
		return nil, "", fmt.Errorf("run %s was cleaned; only a write run whose worktree still exists can be reviewed", author.ID)
	case author.Applied != 0:
		return nil, "", fmt.Errorf("run %s was already applied; only an unapplied write run can be reviewed", author.ID)
	}
	if info, err := os.Stat(author.Worktree); err != nil || !info.IsDir() {
		return nil, "", fmt.Errorf("run %s's worktree %s no longer exists", author.ID, author.Worktree)
	}
	// Commit any edits made in the worktree since the run, as apply does, so the review
	// sees them too.
	if err := worktree.CommitEdits(author, author.Worker); err != nil {
		return nil, "", err
	}
	if author.Commit == author.Start {
		return nil, "", fmt.Errorf("run %s has no changes to review", author.ID)
	}
	// Save the author's record now, before the reviewer runs: a baton killed during the
	// review (or a reviewer that fails) leaves the record with the commit CommitEdits
	// just made, not the stale one from the write.
	if err := run.Save(author); err != nil {
		return nil, "", err
	}
	authorCLI := ""
	if w, err := findWorker(cfg, author.Worker); err == nil {
		authorCLI = w.CLI
	}
	w, err := pickReviewer(cfg, author.Worker, authorCLI, by)
	if err != nil {
		return nil, "", err
	}
	if worktree.OptedOut(author.Repo, w.Name) {
		return nil, "", fmt.Errorf("%s opted out of %s (git config baton.%s false)", author.Repo, w.Name, w.Name)
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return nil, "", err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return nil, "", err
	}
	task, err := os.ReadFile(filepath.Join(runsDir, author.ID, "task.md"))
	if err != nil {
		return nil, "", err
	}
	prompt, err := buildReviewPrompt(author, string(task))
	if err != nil {
		return nil, "", err
	}
	id, err := run.ClaimID("", "review of "+author.ID)
	if err != nil {
		return nil, "", err
	}
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeReview,
		Worker:  w.Name,
		Dir:     author.Worktree,
		Of:      author.ID,
		Created: now(),
	}
	// As for explore: the record exists from the claim, with no status yet, so a
	// review that is still going is never pruned.
	if err := run.Save(res); err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), task, 0o644); err != nil {
		return nil, "", err
	}
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad,
		prompt: prompt, workdir: author.Worktree,
		mode: types.ModeReview,
	})
	if err != nil {
		return nil, "", failRun(res, err)
	}
	res.Verdict = parseVerdict(report)
	if err := run.Save(res); err != nil {
		return nil, "", err
	}
	author.Reviews = append(author.Reviews, run.Review{ID: res.ID, By: w.Name, Verdict: res.Verdict})
	if err := run.Save(author); err != nil {
		return nil, "", err
	}
	return res, report, nil
}

// reviewChanges runs `review --changes`: a worker reviews the working tree's change
// against base, read-only in the repo itself, exactly like a write run's review otherwise.
// The lead made the change, so the reviewer is picked against the lead's worker (another
// cli preferred). No author record is touched; the review's own record holds the verdict.
// It returns the review's record and report.
func reviewChanges(cfg config.Config, repoArg, base, taskFlag, by string) (*run.Record, string, error) {
	dir, err := resolvePath(repoArg)
	if err != nil {
		return nil, "", err
	}
	// The repo must be inside a git work tree; the review runs at its top level.
	dir, err = worktree.Toplevel(dir)
	if err != nil {
		return nil, "", err
	}
	if !worktree.HasCommits(dir) {
		return nil, "", fmt.Errorf("%s has no commits yet; review --changes compares against a commit", dir)
	}
	if base == "" {
		base = "HEAD"
	}
	var note string
	hasNote := taskFlag != ""
	if hasNote {
		data, err := os.ReadFile(taskFlag)
		if err != nil {
			return nil, "", err
		}
		note = string(data)
	}
	lead := cfg.LeadWorker()
	w, err := pickReviewer(cfg, lead.Name, lead.CLI, by)
	if err != nil {
		return nil, "", err
	}
	if worktree.OptedOut(dir, w.Name) {
		return nil, "", fmt.Errorf("%s opted out of %s (git config baton.%s false)", dir, w.Name, w.Name)
	}
	ad, err := adapter.For(w.CLI)
	if err != nil {
		return nil, "", err
	}
	ch, err := worktree.WorkingChange(dir, base)
	if err != nil {
		return nil, "", err
	}
	diff, err := ch.Diff()
	if err != nil {
		return nil, "", err
	}
	if len(bytes.TrimSpace(diff)) == 0 {
		return nil, "", fmt.Errorf("no changes to review in %s (against %s)", dir, base)
	}
	files, err := ch.Files()
	if err != nil {
		return nil, "", err
	}
	prompt, err := buildChangesPrompt(ch, diff, files, note, hasNote)
	if err != nil {
		return nil, "", err
	}
	title := "review of changes in " + filepath.Base(dir)
	id, err := run.ClaimID("", title)
	if err != nil {
		return nil, "", err
	}
	res := &run.Record{
		ID:      id,
		Mode:    types.ModeReview,
		Worker:  w.Name,
		Dir:     dir,
		Title:   title,
		Created: now(),
	}
	// As for explore and a run's review: the record exists from the claim, with no
	// status yet, so a review that is still going is never pruned.
	if err := run.Save(res); err != nil {
		return nil, "", err
	}
	runsDir, err := run.RunsDir()
	if err != nil {
		return nil, "", err
	}
	taskMD := "(no note)"
	if hasNote {
		taskMD = note
	}
	if err := os.WriteFile(filepath.Join(runsDir, id, "task.md"), []byte(taskMD), 0o644); err != nil {
		return nil, "", err
	}
	report, err := runWorker(runRequest{
		res: res, worker: w, adapter: ad,
		prompt: prompt, workdir: dir,
		mode: types.ModeReview,
	})
	if err != nil {
		return nil, "", failRun(res, err)
	}
	res.Verdict = parseVerdict(report)
	if err := run.Save(res); err != nil {
		return nil, "", err
	}
	return res, report, nil
}

// cmdReview reviews a write run's diff with a second worker, read-only, or — with
// --changes — the working tree's own uncommitted changes.
func cmdReview(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("baton review", flag.ContinueOnError)
	by := fs.String("by", "", "reviewing worker (default: the first configured worker with a different cli)")
	changes := fs.Bool("changes", false, "review the working tree's changes instead of a run")
	repoFlag := fs.String("repo", "", "repository whose changes to review (default: current directory)")
	baseFlag := fs.String("base", "", "ref to review the changes against (default: HEAD)")
	taskFlag := fs.String("task", "", "note saying what the change is for")
	flagArgs, positional := splitArgs(fs, args)
	if err := flags(fs, flagArgs); err != nil {
		return err
	}
	if *changes {
		if len(positional) > 0 {
			return usageError{"review --changes takes no run ID"}
		}
		res, report, err := reviewChanges(cfg, *repoFlag, *baseFlag, *taskFlag, *by)
		if err != nil {
			return err
		}
		printResult(res, report)
		return nil
	}
	if *repoFlag != "" || *baseFlag != "" || *taskFlag != "" {
		return usageError{"--repo, --base and --task need --changes"}
	}
	if len(positional) != 1 {
		return usageError{"baton review needs one run ID, or --changes"}
	}
	id := positional[0]
	// The review commits the author's edits and saves the author's record: hold the
	// author run's lock for the whole command. (A review started by write --review runs
	// under the write's own lock on the same run.)
	lock, err := run.LockRun(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	author, err := run.Load(id)
	if err != nil {
		return err
	}
	res, report, err := runReview(cfg, author, *by)
	if err != nil {
		return err
	}
	printResult(res, report)
	return nil
}
