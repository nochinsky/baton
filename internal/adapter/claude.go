package adapter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nochinsky/baton/internal/types"
)

// claude is the Claude Code CLI adapter.
type claude struct{}

func init() { register("claude", claude{}) }

func (claude) Name() string { return "claude" }

// Budgets is claude's budget flags: it honours --max-turns but has no token limit
// flag (MaxTokens is ignored in Argv).
func (claude) Budgets() (bool, bool) { return true, false }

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
// claude flag; baton enforces the time limit itself. The worker's extra Args are
// appended last, after baton's own flags. Thinking "off" means no --effort flag:
// Claude Code's --effort has no off value (vibe's --thinking does).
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
	if r.Thinking != "" && r.Thinking != "off" {
		argv = append(argv, "--effort", r.Thinking)
	}
	return append(argv, r.Args...), true
}

// Lead starts claude interactively as the lead: the guide appended to the system
// prompt, so it holds for the whole session. Thinking "off" means no --effort flag, as
// in Argv. No environment to add.
func (claude) Lead(l LeadRun) ([]string, map[string]string, error) {
	argv := []string{"--append-system-prompt", l.GuideText}
	if l.Model != "" {
		argv = append(argv, "--model", l.Model)
	}
	if l.Thinking != "" && l.Thinking != "off" {
		argv = append(argv, "--effort", l.Thinking)
	}
	return append(argv, l.Args...), nil, nil
}

// Sandbox is the CLI's credentials file, bound writable so claude can refresh its
// token. The rest of ~/.claude and ~/.claude.json stay read-only: a writable settings
// file would let a worker plant hooks or MCP servers that run outside the sandbox
// later. A missing file is skipped by the sandbox. MISTRAL_AUTOREVIEW keeps the
// coordinator's autoreview hook from running inside the worker. No session bus: it
// would let the worker ask the unlocked keyring for any secret.
func (claude) Sandbox(r Run) (Needs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Needs{}, err
	}
	return Needs{
		RO:  []string{filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")},
		RW:  []string{filepath.Join(home, ".claude", ".credentials.json")},
		Env: map[string]string{"MISTRAL_AUTOREVIEW": "0"},
	}, nil
}

// ParseOutcome reads a claude run's outcome from stdout, the single JSON object
// --output-format json prints: the report is its result field and the status comes from
// the report's STATUS line, as with vibe. The run failed when stdout isn't that JSON,
// is_error is true or the exit code is non-zero; the error is then the subtype and
// api_error_status (when set) plus the last 5 stderr lines. Usage sums the cache tokens
// into the input. An api_error_status of 500, 502, 503 or 529 (overloaded) is transient;
// a failure whose text names a spent account (quota or rate limit, 429 included) is
// recorded in Spent and is never transient.
func (claude) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	var e *claudeResult
	jsonErr := json.Unmarshal([]byte(stdout), &e)
	failed := jsonErr != nil || e == nil || e.IsError || code != 0
	var oc Outcome
	if e != nil {
		oc.Report = strings.TrimSpace(e.Result)
	}
	if failed {
		oc.Status = types.StatusFailed
	} else if s, ok := reportStatus(oc.Report); ok {
		oc.Status = s
	} else {
		oc.Status = types.StatusUnknown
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
	detectSpent(&oc, claudeSpentPatterns)
	return oc
}
