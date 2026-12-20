package adapter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// claude is the Claude Code CLI adapter.
type claude struct{}

func (claude) Name() string { return "claude" }

// claudeResult is the single JSON object `claude -p --output-format json` prints.
type claudeResult struct {
	Subtype        string   `json:"subtype"`
	IsError        bool     `json:"is_error"`
	APIErrorStatus *int     `json:"api_error_status"`
	Result         string   `json:"result"`
	StopReason     string   `json:"stop_reason"`
	TerminalReason string   `json:"terminal_reason"`
	TotalCostUSD   *float64 `json:"total_cost_usd"`
	Usage          *struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
	} `json:"usage"`
}

// Argv builds the claude argv for a run. The prompt goes on stdin, not in an argv
// string: a prompt can be too long for one argv entry. MaxTokens and TimeLimit have no
// claude flag; baton enforces the time limit itself.
func (claude) Argv(r Run) ([]string, bool) {
	argv := []string{
		"-p",
		"--output-format", "json",
		"--no-session-persistence",
		"--settings", `{"disableAllHooks":true}`,
		"--permission-mode", "bypassPermissions",
		"--max-turns", strconv.Itoa(r.MaxTurns),
	}
	if r.ReadOnly {
		argv = append(argv, "--disallowedTools", "Edit,Write,NotebookEdit")
		for _, d := range r.AddDirs {
			argv = append(argv, "--add-dir", d)
		}
	}
	if r.Model != "" {
		argv = append(argv, "--model", r.Model)
	}
	if r.Thinking != "" {
		argv = append(argv, "--effort", r.Thinking)
	}
	return argv, true
}

// SandboxRW is the CLI's credentials file, bound writable so claude can refresh its
// token. The rest of ~/.claude and ~/.claude.json stay read-only: a writable settings
// file would let a worker plant hooks or MCP servers that run outside the sandbox
// later. A missing file is skipped by the sandbox.
func (claude) SandboxRW() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return []string{filepath.Join(home, ".claude", ".credentials.json")}, nil
}

// SandboxEnv keeps the coordinator's autoreview hook from running inside the worker.
func (claude) SandboxEnv() map[string]string {
	return map[string]string{"MISTRAL_AUTOREVIEW": "0"}
}

// SandboxBus is false: claude needs no session bus, and the bus would let the worker
// ask the unlocked keyring for any secret.
func (claude) SandboxBus() bool { return false }

// ParseOutcome reads a claude run's outcome from stdout, the single JSON object
// --output-format json prints: the report is its result field and the status comes from
// the report's STATUS line, as with vibe. The run failed when stdout isn't that JSON,
// is_error is true or the exit code is non-zero; the error is then the subtype and
// api_error_status (when set) plus the last 5 stderr lines. Usage sums the cache tokens
// into the input. An api_error_status of 500, 502, 503 or 529 (overloaded) is transient;
// 429 is quota, which routing will handle later.
func (claude) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	var e *claudeResult
	jsonErr := json.Unmarshal([]byte(stdout), &e)
	failed := jsonErr != nil || e == nil || e.IsError || code != 0
	var oc Outcome
	if e != nil {
		oc.Report = strings.TrimSpace(e.Result)
	}
	if failed {
		oc.Status = "failed"
	} else if s, ok := reportStatus(oc.Report); ok {
		oc.Status = s
	} else {
		oc.Status = "unknown"
	}
	if e != nil && (e.Usage != nil || e.TotalCostUSD != nil) {
		u := &Usage{CostUSD: e.TotalCostUSD}
		if e.Usage != nil {
			in := e.Usage.InputTokens + e.Usage.CacheReadInputTokens + e.Usage.CacheCreationInputTokens
			u.InputTokens = &in
			cached := e.Usage.CacheReadInputTokens
			u.CachedInputTokens = &cached
			out := e.Usage.OutputTokens
			u.OutputTokens = &out
		}
		u.StopReason = e.TerminalReason
		if u.StopReason == "" {
			u.StopReason = e.StopReason
		}
		oc.Usage = u
	}
	if failed {
		var msg string
		if e != nil {
			msg = e.Subtype
			if e.APIErrorStatus != nil {
				s := fmt.Sprintf("api_error_status %d", *e.APIErrorStatus)
				if msg == "" {
					msg = s
				} else {
					msg += " (" + s + ")"
				}
				switch *e.APIErrorStatus {
				case 500, 502, 503, 529:
					oc.Transient = true
				}
			}
		}
		if tail := tailLines(stderrText(stderrLog), 5); tail != "" {
			if msg != "" {
				msg += ": "
			}
			msg += tail
		}
		oc.Error = msg
	}
	return oc
}
