package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nochinsky/baton/internal/types"
)

// agy is the Google Antigravity CLI adapter (agy -p).
type agy struct{}

func init() { register("agy", agy{}) }

func (agy) Name() string { return "agy" }

// Budgets is agy's budget flags: it has no turn or token limit flags, so both are
// ignored (the time limit is baton's own).
func (agy) Budgets() (bool, bool) { return false, false }

// Argv builds the agy argv for a run. agy does not read the prompt from stdin, and a
// long prompt can't go in one argv string, so -p= carries a short pointer to the prompt
// file instead (the = form is required: -p takes the next argument as its value). The
// prompt file lives in the run's directory, which the sandbox binds read-only at the
// same path, so agy reads it there. Read-only runs get --mode plan. --no-server keeps
// agy on an embedded server, not the user's shared one. --dangerously-skip-permissions
// is on purpose: baton's bubblewrap is the sandbox. agy has no turn or token limit
// flags, so MaxTurns and MaxTokens are ignored; it has --print-timeout, but baton's own
// time limit is used. Thinking "off" means no --effort flag: agy's --effort values are
// none|low|medium|high|xhigh|max, with no off value. The worker's extra Args go last,
// just before the -p= pointer.
func (agy) Argv(r Run) ([]string, bool) {
	argv := []string{
		"--output-format", "json",
		"--no-server",
		"--dangerously-skip-permissions",
	}
	if r.ReadOnly {
		argv = append(argv, "--mode", "plan")
	}
	if r.Model != "" {
		argv = append(argv, "--model", r.Model)
	}
	if r.Thinking != "" && r.Thinking != "off" {
		argv = append(argv, "--effort", r.Thinking)
	}
	if r.ReadOnly {
		for _, d := range r.AddDirs {
			argv = append(argv, "--add-dir", d)
		}
	}
	argv = append(argv, r.Args...)
	pointer := "-p=Your task is in the file " + r.PromptFile + ". Read it first and follow it exactly."
	return append(argv, pointer), false
}

// Lead starts agy interactively as the lead. agy has no system-prompt option, only an
// initial prompt, so -i= (the = form, as -p= in Argv) carries a short pointer to the
// guide file: weaker than a system prompt, but universal. (A custom agent would carry it
// as instructions, but agy finds agents only in the user's ~/.gemini/config or the
// repo's .agents/, which baton must not write.) agy holds the prompt until sign-in and
// the folder-trust question are done; in a real terminal it reads the guide and says it
// is ready. Thinking "off" means no --effort flag, as in Argv. No environment to add.
func (agy) Lead(l LeadRun) ([]string, map[string]string, error) {
	prompt := "Read the file " + l.GuideFile + " now: it explains your role in this session." +
		" Then reply with one line saying you are ready, and wait for my first request."
	argv := []string{"-i=" + prompt}
	if l.Model != "" {
		argv = append(argv, "--model", l.Model)
	}
	if l.Thinking != "" && l.Thinking != "off" {
		argv = append(argv, "--effort", l.Thinking)
	}
	return append(argv, l.Args...), nil, nil
}

// Sandbox gives agy the session bus and a writable bin directory of its own. The bus:
// agy's sign-in is in the OS keyring, and without the bus it reports "not logged in"
// and tries to open a browser. The bin directory: agy writes helper binaries to
// ~/.gemini/antigravity-cli/bin, which the user's own agy runs later, so that directory
// must never be writable from the sandbox; the run's <OutputDir>/agy-bin is mounted
// read-write there instead, and everything else in ~/.gemini stays read-only. The mount
// point is created on the host when missing: bwrap needs it to exist, the sandbox's
// root being bound read-only.
func (agy) Sandbox(r Run) (Needs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Needs{}, err
	}
	bin := filepath.Join(r.OutputDir, "agy-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return Needs{}, err
	}
	dst := filepath.Join(home, ".gemini", "antigravity-cli", "bin")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return Needs{}, err
	}
	return Needs{
		RO:     []string{filepath.Join(home, ".gemini")},
		Mounts: []Mount{{Src: bin, Dst: dst, RW: true}},
		Bus:    true,
	}, nil
}

// agyResult is the single JSON object `agy --output-format json` prints on stdout.
// Only the fields baton reads are decoded; unknown fields are ignored.
type agyResult struct {
	Status         string `json:"status"`          // "SUCCESS" or "ERROR"
	Response       string `json:"response"`        // the report
	Error          string `json:"error"`           // the failure message
	FinishedReason string `json:"finished_reason"` // why the turn stopped, when reported
	Usage          *struct {
		InputTokens     int64 `json:"input_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
		ThinkingTokens  int64 `json:"thinking_tokens"`
		CacheReadTokens int64 `json:"cache_read_tokens"`
	} `json:"usage"`
}

// agyLogLine matches agy's glog log lines on stderr (I1220 ..., W1220 ..., E1220 ...: a
// letter, four digits, a space). agy logs a lot there; the noise is not part of the
// failure.
var agyLogLine = regexp.MustCompile(`^[A-Z]\d{4} `)

// ParseOutcome reads an agy run's outcome from stdout, the single JSON object
// --output-format json prints: the report is its response field and the status comes
// from the report's STATUS line, as with the other adapters. The run failed when stdout
// isn't that JSON, the status field isn't "SUCCESS" or the exit code is non-zero; the
// error is then the error field plus the last 5 stderr lines that don't start with a
// glog prefix. Usage sums the cache-read tokens into the input and the thinking tokens
// into the output; the stop reason is finished_reason, else the lowercased status
// field. A failure message naming an overloaded server (500, 502, 503, 529) is
// transient, as with codex; a failure whose text names a spent account (quota or rate
// limit, 429 included) is recorded in Spent and is never transient.
func (agy) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	var e *agyResult
	jsonErr := json.Unmarshal([]byte(stdout), &e)
	failed := jsonErr != nil || e == nil || e.Status != "SUCCESS" || code != 0
	var oc Outcome
	if e != nil {
		oc.Report = strings.TrimSpace(e.Response)
	}
	if failed {
		oc.Status = types.StatusFailed
	} else if s, ok := reportStatus(oc.Report); ok {
		oc.Status = s
	} else {
		oc.Status = types.StatusUnknown
	}
	if e != nil && e.Usage != nil {
		in := e.Usage.InputTokens + e.Usage.CacheReadTokens
		cached := e.Usage.CacheReadTokens
		out := e.Usage.OutputTokens + e.Usage.ThinkingTokens
		u := &Usage{InputTokens: &in, CachedInputTokens: &cached, OutputTokens: &out}
		u.StopReason = e.FinishedReason
		if u.StopReason == "" {
			u.StopReason = strings.ToLower(e.Status)
		}
		oc.Usage = u
	}
	if failed {
		var msg string
		if e != nil {
			msg = e.Error
			if codexTransient(msg) {
				oc.Transient = true
			}
		}
		if tail := agyStderrTail(stderrText(stderrLog)); tail != "" {
			if msg != "" {
				msg += ": "
			}
			msg += tail
		}
		oc.Error = msg
	}
	detectSpent(&oc, agySpentPatterns)
	return oc
}

// agyStderrTail joins the last 5 stderr lines that don't start with a glog prefix.
func agyStderrTail(text string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if agyLogLine.MatchString(line) {
			continue
		}
		kept = append(kept, line)
	}
	return tailLines(strings.Join(kept, "\n"), 5)
}
