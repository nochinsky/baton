package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nochinsky/baton/internal/types"
)

// codex is the OpenAI Codex CLI adapter (codex exec).
type codex struct{}

func init() { register("codex", codex{}) }

func (codex) Name() string { return "codex" }

// Budgets is codex's budget flags: it has no turn or token limit flags, so both are
// ignored (the time limit is baton's own).
func (codex) Budgets() (bool, bool) { return false, false }

// Argv builds the codex argv for a run; the prompt goes on stdin (the trailing "-"
// makes codex read it). Codex's own sandbox and approvals are off on purpose: baton's
// bubblewrap is the sandbox (codex cannot nest its own inside it), and read-only runs
// are read-only because bubblewrap makes them so. Codex has no turn or token limit
// flags, so MaxTurns and MaxTokens are ignored; the time limit is baton's. Thinking
// "off" means no model_reasoning_effort override. The worker's extra Args go last,
// just before the "-" (e.g. a profile: args = ["-p", "local"]).
func (codex) Argv(r Run) ([]string, bool) {
	argv := []string{
		"exec",
		"--json",
		"--ephemeral",
		"--skip-git-repo-check",
		"--dangerously-bypass-approvals-and-sandbox",
		"-c", `approval_policy="never"`,
		"-C", r.Workdir,
	}
	if r.Model != "" {
		argv = append(argv, "-m", r.Model)
	}
	if r.Thinking != "" && r.Thinking != "off" {
		argv = append(argv, "-c", `model_reasoning_effort="`+r.Thinking+`"`)
	}
	if r.ReadOnly {
		for _, d := range r.AddDirs {
			argv = append(argv, "--add-dir", d)
		}
	}
	argv = append(argv, r.Args...)
	return append(argv, "-"), true
}

// Lead starts codex interactively as the lead (no exec subcommand): the guide as
// developer_instructions, quoted as a TOML basic string so it survives the command
// line exactly. Thinking "off" means no model_reasoning_effort override, as in Argv.
// No environment to add.
func (codex) Lead(l LeadRun) ([]string, map[string]string, error) {
	argv := []string{"-c", "developer_instructions=" + tomlBasicString(l.GuideText)}
	if l.Model != "" {
		argv = append(argv, "-m", l.Model)
	}
	if l.Thinking != "" && l.Thinking != "off" {
		argv = append(argv, "-c", `model_reasoning_effort="`+l.Thinking+`"`)
	}
	return append(argv, l.Args...), nil, nil
}

// Sandbox gives codex a private writable home per run: its state is SQLite, so
// CODEX_HOME points at a directory under the run's export dir, created here. The
// user's config is mounted into it read-only (config.toml, every profile
// *.config.toml, AGENTS.md) when it exists, so a profile named in the worker's args
// resolves inside the private home; auth.json is mounted read-write when it exists,
// because a ChatGPT sign-in refreshes its token there. The user's real ~/.codex stays
// read-only, so a worker can't change the config the user's own codex loads.
func (codex) Sandbox(r Run) (Needs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Needs{}, err
	}
	codexHome := filepath.Join(r.OutputDir, "codex-home")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		return Needs{}, err
	}
	needs := Needs{Env: map[string]string{"CODEX_HOME": codexHome}}
	dir := filepath.Join(home, ".codex")
	ro := []string{filepath.Join(dir, "config.toml")}
	profiles, _ := filepath.Glob(filepath.Join(dir, "*.config.toml"))
	ro = append(ro, profiles...)
	ro = append(ro, filepath.Join(dir, "AGENTS.md"))
	for _, src := range ro {
		if _, err := os.Stat(src); err != nil {
			continue // mounted only when it exists
		}
		needs.Mounts = append(needs.Mounts, Mount{Src: src, Dst: filepath.Join(codexHome, filepath.Base(src))})
	}
	auth := filepath.Join(dir, "auth.json")
	if _, err := os.Stat(auth); err == nil {
		needs.Mounts = append(needs.Mounts, Mount{Src: auth, Dst: filepath.Join(codexHome, "auth.json"), RW: true})
	}
	return needs, nil
}

// codexUsage is the usage object of a turn.completed event.
type codexUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// codexEvent is one JSON line of `codex exec --json` stdout. Only the fields baton
// reads are decoded; unknown events and fields are ignored.
type codexEvent struct {
	Type     string   `json:"type"`
	Message  string   `json:"message"`
	ResetsAt *float64 `json:"resets_at"`
	Error    *struct {
		Message  string   `json:"message"`
		ResetsAt *float64 `json:"resets_at"`
	} `json:"error"`
	Item *struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Message  string `json:"message"`
		Severity string `json:"severity"`
	} `json:"item"`
	Usage *codexUsage `json:"usage"`
}

// ParseOutcome reads a codex run's outcome from the JSON lines on stdout: the report
// is the text of the last agent_message item and the status comes from its STATUS
// line, as with the other adapters. The run failed when a turn.failed or top-level
// error event arrived, an item error that is not a warning arrived, no turn.completed
// was seen, or the exit code is non-zero; the error is then those messages plus the
// last 5 stderr lines. The usage is the last turn.completed's: output tokens include
// the reasoning tokens, and the stop reason is "completed". A failure message naming
// an overloaded server (500, 502, 503, 529) is transient; a failure whose text names a
// spent account (quota or rate limit, 429 included) is recorded in Spent, with the
// resets_at time when the failure JSON carries one, and is never transient.
func (codex) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	var oc Outcome
	var failures []string
	var resetsAt *float64
	var lastUsage *codexUsage
	sawCompleted := false
	failed := code != 0
	for _, line := range strings.Split(stdout, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e codexEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			continue // not a JSON line: skipped, leniently
		}
		switch e.Type {
		case "item.completed":
			if e.Item == nil {
				continue
			}
			switch e.Item.Type {
			case "agent_message":
				oc.Report = strings.TrimSpace(e.Item.Text) // the last one wins
			case "error":
				// A warning item (e.g. a deprecated flag) is not a failure.
				if !strings.EqualFold(e.Item.Severity, "warning") {
					failed = true
					failures = append(failures, e.Item.Message)
				}
			}
		case "turn.completed":
			sawCompleted = true
			if e.Usage != nil {
				u := *e.Usage // the last turn.completed wins
				lastUsage = &u
			}
		case "turn.failed":
			failed = true
			msg := e.Message
			if e.Error != nil && e.Error.Message != "" {
				msg = e.Error.Message
			}
			failures = append(failures, msg)
			if r := codexResetsAt(&e); r != nil {
				resetsAt = r
			}
		case "error":
			failed = true
			msg := e.Message
			if msg == "" && e.Error != nil {
				msg = e.Error.Message
			}
			failures = append(failures, msg)
			if r := codexResetsAt(&e); r != nil {
				resetsAt = r
			}
		}
	}
	if !sawCompleted {
		failed = true
	}
	if sawCompleted {
		u := &Usage{StopReason: "completed"}
		if lastUsage != nil {
			in := lastUsage.InputTokens
			cached := lastUsage.CachedInputTokens
			out := lastUsage.OutputTokens + lastUsage.ReasoningOutputTokens
			u.InputTokens = &in
			u.CachedInputTokens = &cached
			u.OutputTokens = &out
		}
		oc.Usage = u
	}
	if !failed {
		if s, ok := reportStatus(oc.Report); ok {
			oc.Status = s
		} else {
			oc.Status = types.StatusUnknown
		}
		return oc
	}
	oc.Status = types.StatusFailed
	for _, msg := range failures {
		if codexTransient(msg) {
			oc.Transient = true
			break
		}
	}
	msg := strings.Join(failures, " | ")
	if tail := tailLines(stderrText(stderrLog), 5); tail != "" {
		if msg != "" {
			msg += ": "
		}
		msg += tail
	}
	oc.Error = msg
	detectSpent(&oc, codexSpentPatterns)
	if oc.Spent != "" && resetsAt != nil {
		oc.ResetAt = *resetsAt
	}
	return oc
}

// codexTransient reports whether a codex failure message looks transient: the server
// was overloaded. The space before the status code keeps "1500" from matching " 500";
// 429 (rate limit, quota) is deliberately not transient.
func codexTransient(msg string) bool {
	l := strings.ToLower(msg)
	for _, pat := range []string{"overloaded", " 500", " 502", " 503", " 529"} {
		if strings.Contains(l, pat) {
			return true
		}
	}
	return false
}
