// Package adapter knows each worker CLI: the argv for a run, what the CLI needs inside
// the sandbox, and how to read the run's outcome. Only adapters know a CLI's flags, exit
// codes and export format.
package adapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/nochinsky/baton/internal/types"
)

// Run describes one round of work for Argv and Sandbox.
type Run struct {
	PromptFile string   // file with the prompt
	Workdir    string   // the directory the CLI works in
	ReadOnly   bool     // explore: the CLI may not edit; AddDirs stay readable
	MaxTurns   int      // budget: agent turns
	MaxTokens  int      // budget: tokens
	TimeLimit  int      // budget: seconds
	Model      string   // optional model override
	Thinking   string   // optional thinking level
	OutputDir  string   // where the CLI writes its machine-readable export
	AddDirs    []string // explore: extra readable directories
	Args       []string // the worker's extra arguments, placed as the adapter documents
}

// LeadRun describes the interactive lead session for Lead: the worker's own model,
// thinking and extra args, and the guide baton wrote for it.
type LeadRun struct {
	GuideFile string   // the guide, already written to this file
	GuideText string   // the guide's text
	Dir       string   // a private directory the adapter may write files into
	Model     string   // the worker's model, if any
	Thinking  string   // the worker's thinking level, if any
	Args      []string // the worker's extra arguments, placed as the adapter documents
}

// Mount is one host path bound at another path inside the sandbox.
type Mount struct {
	Src, Dst string
	RW       bool // default read-only
}

// Needs is what a CLI needs inside the sandbox for one run.
type Needs struct {
	RO     []string          // host paths readable even where the sandbox hides their parent (the CLI's own config); missing ones skipped
	RW     []string          // host paths (files or dirs) bound writable at the same path; missing ones skipped; never masked by the hidden lists
	Mounts []Mount           // host paths bound at another path; missing sources skipped
	Env    map[string]string // environment to set (overrides the sandbox's own TMPDIR, XDG_CACHE_HOME, ...)
	Bus    bool              // the D-Bus session bus (keyring sign-in)
}

// Usage is a run's token usage, as the CLI's export reported it. Fields the CLI did
// not report stay nil (a run that never started has "usage": null).
type Usage struct {
	InputTokens       *int64   `json:"input_tokens,omitempty"`
	CachedInputTokens *int64   `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int64   `json:"output_tokens,omitempty"`
	CostUSD           *float64 `json:"cost_usd,omitempty"` // when the CLI reports it
	StopReason        string   `json:"stop_reason,omitempty"`
}

// Outcome is what a run produced, as the adapter reads it from the CLI's exit code,
// stdout and export.
type Outcome struct {
	Report    string       // the CLI's stdout, trimmed
	Status    types.Status // done, partial, blocked, failed, unknown, timed out
	Limit     string       // which limit the run hit: types.LimitTime, LimitTokens, LimitTurns; "" when none
	Usage     *Usage       // nil when the CLI reported no usage
	Error     string       // on failure: the last lines of stderr
	Transient bool         // the failure is transient (e.g. the OS keyring timed out): worth one retry
	Spent     string       // on failure only: types.SpentQuota (plan/usage limit, credits) or types.SpentRate (rate limited, retry soon); "" otherwise
	ResetAt   float64      // unix seconds when the CLI said the limit resets; 0 if unknown
}

// spentPattern is one substring that marks a failure text as the worker's account
// being spent. Each adapter keeps its own table, in its own file; matching is
// case-insensitive and the first matching pattern wins.
type spentPattern struct {
	substr string
	kind   string // types.SpentQuota or types.SpentRate
}

// detectSpent sets oc.Spent from the failure text oc.Error carries — the error fields
// plus the stderr tail the adapter built, never the report or the raw stdout, which
// can legitimately mention these words (a worker reviewing code about rate limits) —
// and only when the outcome failed. A spent outcome is never Transient: no immediate
// retry.
func detectSpent(oc *Outcome, patterns []spentPattern) {
	if oc.Status != types.StatusFailed || oc.Error == "" {
		return
	}
	text := strings.ToLower(oc.Error)
	for _, p := range patterns {
		if strings.Contains(text, strings.ToLower(p.substr)) {
			oc.Spent = p.kind
			oc.Transient = false
			return
		}
	}
}

// An Adapter is one worker CLI.
type Adapter interface {
	// Name is the CLI's binary name on PATH, e.g. "vibe".
	Name() string
	// Budgets reports which of the --max-turns / --max-tokens budget flags the CLI
	// honours. A flag the CLI ignores is reported to the user on stderr rather than
	// silently dropped; the time limit is always baton's own.
	Budgets() (turns, tokens bool)
	// Argv builds the CLI's argv (without the binary) for a run and reports whether the
	// prompt goes on the command's stdin (a prompt can be too long for one argv string)
	// rather than in an argv flag.
	Argv(r Run) (argv []string, promptStdin bool)
	// Sandbox returns the CLI's needs for run r (r.OutputDir exists and is writable).
	// It may create directories under r.OutputDir.
	Sandbox(r Run) (Needs, error)
	// ParseOutcome reads the exit code, stdout, export dir and stderr log into an
	// Outcome.
	ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome
	// Lead returns how to start the CLI interactively as the lead: the argv after the
	// command name, and environment to add. guideFile holds the guide (already written);
	// dir is a private directory the adapter may write files into.
	Lead(l LeadRun) (argv []string, env map[string]string, err error)
}

// adapters holds the registered adapters by cli name. Each adapter file registers
// itself from its own init(), so adding an adapter means adding files only.
var adapters = map[string]Adapter{}

// register adds an adapter under its cli name; adapter files call it from init().
func register(name string, a Adapter) { adapters[name] = a }

// Names returns the registered cli names, sorted.
func Names() []string {
	names := make([]string, 0, len(adapters))
	for name := range adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// For returns the adapter for a cli name from the config.
func For(cli string) (Adapter, error) {
	if a, ok := adapters[cli]; ok {
		return a, nil
	}
	return nil, fmt.Errorf("unknown cli %q (known: %s)", cli, strings.Join(Names(), ", "))
}

// statusRE matches a report's STATUS line, as the preambles ask for: STATUS: done,
// STATUS: partial or STATUS: blocked, case-insensitive, optionally in bold markers.
// The value must be whole: only bold markers, an optional final period and whitespace
// may follow it before the end of the line, so "STATUS: done-ish" does not parse as
// done while "STATUS: done." and "**STATUS: done**" do.
var statusRE = regexp.MustCompile(`(?im)^\s*\**STATUS:?\**:?\s*\**\s*(done|partial|blocked)\**\.?\s*$`)

// reportStatus returns the status named in the report's last STATUS line, and whether
// the report has one. Both adapters read the status this way, as run_vibe did.
func reportStatus(report string) (types.Status, bool) {
	m := statusRE.FindAllStringSubmatch(report, -1)
	if len(m) == 0 {
		return "", false
	}
	return types.Status(strings.ToLower(m[len(m)-1][1])), true
}

// stderrText reads a run's stderr log, normalizing CRLF; a missing log reads as empty.
func stderrText(stderrLog string) string {
	data, err := os.ReadFile(stderrLog)
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// tailLines joins the last n lines of text with " | ", as the failure error did.
func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// tomlBasicString quotes s as a TOML basic string on one line. A JSON string is one
// (the same escapes); the encoder's HTML escaping is off so <, > and & are not
// \u-escaped, and Go never escapes /. Used where a CLI takes instructions as a TOML
// value on its command line or in a profile file.
func tomlBasicString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return `""` // unreachable: a string always encodes into a bytes.Buffer
	}
	return strings.TrimSuffix(b.String(), "\n")
}
