// Package adapter knows each worker CLI: the argv for a run, what the CLI needs inside
// the sandbox, and how to read the run's outcome. Only adapters know a CLI's flags, exit
// codes and export format.
package adapter

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Run describes one round of work for Argv.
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
	Report    string // the CLI's stdout, trimmed
	Status    string // done, partial, blocked, failed, unknown, timed out, ...
	Usage     *Usage // nil when the CLI reported no usage
	Error     string // on failure: the last lines of stderr
	Transient bool   // the failure is transient (e.g. the OS keyring timed out): worth one retry
}

// An Adapter is one worker CLI.
type Adapter interface {
	// Name is the CLI's binary name on PATH, e.g. "vibe".
	Name() string
	// Argv builds the CLI's argv (without the binary) for a run and reports whether the
	// prompt goes on the command's stdin (a prompt can be too long for one argv string)
	// rather than in an argv flag.
	Argv(r Run) (argv []string, promptStdin bool)
	// SandboxRW returns extra paths the CLI needs writable inside the sandbox: files or
	// directories, created by the adapter when the CLI needs them to exist. Missing ones
	// are skipped, and a listed path is not masked by the sandbox's hidden lists.
	SandboxRW() ([]string, error)
	// SandboxEnv returns extra environment to set for the CLI inside the sandbox.
	SandboxEnv() map[string]string
	// SandboxBus reports whether the CLI needs the session D-Bus inside the sandbox.
	// The bus reaches the unlocked keyring (org.freedesktop.secrets), so only a CLI
	// that needs it gets it: vibe's Mistral sign-in lives in the keyring.
	SandboxBus() bool
	// ParseOutcome reads the exit code, stdout, export dir and stderr log into an
	// Outcome.
	ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome
}

var adapters = map[string]Adapter{
	"vibe":   vibe{},
	"claude": claude{},
}

// For returns the adapter for a cli name from the config.
func For(cli string) (Adapter, error) {
	if a, ok := adapters[cli]; ok {
		return a, nil
	}
	var known []string
	for name := range adapters {
		known = append(known, name)
	}
	sort.Strings(known)
	return nil, fmt.Errorf("unknown cli %q (known: %s)", cli, strings.Join(known, ", "))
}

// statusRE matches a report's STATUS line, as the preambles ask for: STATUS: done,
// STATUS: partial or STATUS: blocked, case-insensitive, optionally in bold markers.
var statusRE = regexp.MustCompile(`(?im)^\s*\**STATUS:?\**:?\s*\**\s*(done|partial|blocked)`)

// reportStatus returns the status named in the report's last STATUS line, and whether
// the report has one. Both adapters read the status this way, as run_vibe did.
func reportStatus(report string) (string, bool) {
	m := statusRE.FindAllStringSubmatch(report, -1)
	if len(m) == 0 {
		return "", false
	}
	return strings.ToLower(m[len(m)-1][1]), true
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
