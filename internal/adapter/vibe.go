package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nochinsky/baton/internal/types"
)

// vibe is the Mistral Vibe CLI adapter.
type vibe struct{}

func init() { register("vibe", vibe{}) }

func (vibe) Name() string { return "vibe" }

// Budgets is vibe's budget flags: it honours both --max-turns and --max-tokens.
func (vibe) Budgets() (bool, bool) { return true, true }

// Argv builds the vibe argv for a run, as vibe-task's run_vibe did; the prompt goes in
// --prompt-file, not on stdin. The worker's extra Args are appended last, after
// baton's own flags.
func (vibe) Argv(r Run) ([]string, bool) {
	argv := []string{
		"--prompt-file", r.PromptFile,
		"--workdir", r.Workdir,
		"--trust",
		"--max-turns", strconv.Itoa(r.MaxTurns),
		"--max-tokens", strconv.Itoa(r.MaxTokens),
		"--time-limit", strconv.Itoa(r.TimeLimit),
		"--output", "text",
		"--output-dir", r.OutputDir,
	}
	if r.ReadOnly {
		argv = append(argv, "--disabled-tools", "edit", "--disabled-tools", "write_file")
		for _, d := range r.AddDirs {
			argv = append(argv, "--add-dir", d)
		}
	}
	if r.Model != "" {
		argv = append(argv, "--model", r.Model)
	}
	if r.Thinking != "" {
		argv = append(argv, "--thinking", r.Thinking)
	}
	return append(argv, r.Args...), false
}

// Lead starts vibe interactively as the lead: a custom agent profile carrying the
// guide's instructions, written into the private dir and named through VIBE_AGENT_PATHS
// so the user's own vibe config is never touched; --agent selects it. Thinking "off"
// means no --thinking flag here (unlike Argv, which passes it through: a run's sandbox
// has no default to fall back to, the lead session does).
func (vibe) Lead(l LeadRun) ([]string, map[string]string, error) {
	agentsDir := filepath.Join(l.Dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		return nil, nil, err
	}
	profile := "display_name = \"baton lead\"\n" +
		"description = \"Leads a baton session: hands work to the other agents.\"\n" +
		"instructions = " + tomlBasicString(l.GuideText) + "\n"
	if err := os.WriteFile(filepath.Join(agentsDir, "baton-lead.toml"), []byte(profile), 0o644); err != nil {
		return nil, nil, err
	}
	paths, err := json.Marshal([]string{agentsDir})
	if err != nil {
		return nil, nil, err
	}
	argv := []string{"--agent", "baton-lead"}
	if l.Model != "" {
		argv = append(argv, "--model", l.Model)
	}
	if l.Thinking != "" && l.Thinking != "off" {
		argv = append(argv, "--thinking", l.Thinking)
	}
	argv = append(argv, l.Args...)
	return argv, map[string]string{"VIBE_AGENT_PATHS": string(paths)}, nil
}

// Sandbox is vibe's log dir, bound writable, with session logging turned off (the
// run's report is the record) and the session bus on: vibe reads its Mistral sign-in
// from the OS keyring over the bus.
func (vibe) Sandbox(r Run) (Needs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Needs{}, err
	}
	dir := filepath.Join(home, ".vibe", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Needs{}, err
	}
	return Needs{
		RO:  []string{filepath.Join(home, ".vibe")},
		RW:  []string{dir},
		Env: map[string]string{"VIBE_SESSION_LOGGING__ENABLED": "false"},
		Bus: true,
	}, nil
}

// ParseOutcome reads a vibe run's outcome, as vibe-task's run_vibe computed it: the
// report is stdout trimmed; the status comes from the last STATUS line, else from the
// exit code and whether the report is empty; the usage comes from export.json files
// under outputDir; on failure the error is the last 5 lines of the stderr log, and a
// stderr naming the OS keyring timeout marks the failure transient. Vibe exits 3 for
// any of its limits, so which limit was hit is read from the export's outcome
// (time_limit, token_limit, turn_limit), not assumed from the exit code. A failure
// whose text names a spent account (quota or rate limit) is recorded in Spent, with
// the reset date when the text names one, and is never transient.
func (vibe) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	report := strings.TrimSpace(stdout)
	status, hasStatus := reportStatus(report)
	if !hasStatus {
		switch {
		case code != 0, report == "":
			// Exit 3 too: it becomes "timed out" below, after the failure block has
			// kept stderr's explanation.
			status = types.StatusFailed
		default:
			status = types.StatusUnknown
		}
	}
	oc := Outcome{Report: report, Status: status}
	// The export's outcome names which of vibe's limits the run hit, if any; the last
	// export.json wins, as for the usage.
	var exportOutcome string
	filepath.Walk(outputDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Name() != "export.json" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var e map[string]any
		if json.Unmarshal(data, &e) != nil || e == nil {
			return nil // bad JSON or not an object: skipped, as the Python skipped them
		}
		u, _ := e["usage"].(map[string]any) // a run that never started has "usage": null
		usage := &Usage{
			InputTokens:       int64Field(u, "input_tokens"),
			CachedInputTokens: int64Field(u, "cached_input_tokens"),
			OutputTokens:      int64Field(u, "output_tokens"),
			CostUSD:           float64Field(u, "cost_usd"),
		}
		if usage.CostUSD == nil {
			usage.CostUSD = float64Field(e, "cost_usd")
		}
		if s, ok := e["stop_reason"].(string); ok && s != "" {
			usage.StopReason = s
		} else if s, ok := e["outcome"].(string); ok && s != "" {
			usage.StopReason = s
		}
		if s, ok := e["outcome"].(string); ok {
			exportOutcome = s
		}
		oc.Usage = usage
		return nil
	})
	if code == 3 {
		// Vibe exits 3 for any of its limits; the export's outcome says which one.
		// Without an export that names a limit (vibe died before writing it, or the
		// outcome names no limit) the old assumption stands: the time limit. A
		// reported status is kept and the limit recorded separately; no STATUS line
		// means the run timed out (after the failure block below, which keeps
		// stderr's explanation and still notices a spent quota).
		oc.Limit = vibeLimit(exportOutcome)
		if oc.Limit == "" {
			oc.Limit = types.LimitTime
		}
	}
	if oc.Status == types.StatusFailed {
		text := stderrText(stderrLog)
		// Vibe's message when the OS keyring times out on sign-in; the run is
		// worth one retry. It counts anywhere in stderr, not just the tail.
		oc.Transient = strings.Contains(text, "keyring has not answered")
		oc.Error = tailLines(text, 5)
		detectSpent(&oc, vibeSpentPatterns)
		if oc.Spent != "" {
			oc.ResetAt = vibeResetAt(oc.Error)
		}
	}
	if code == 3 {
		oc.Status = oc.Status.WithLimit()
	}
	return oc
}

// vibeLimit maps a vibe export's outcome value to the limit it names: time_limit to
// the time limit, token_limit to the token limit, turn_limit to the turn limit. Any
// other value ("finished", "config_error", ...) names no limit.
func vibeLimit(outcome string) string {
	switch outcome {
	case "time_limit":
		return types.LimitTime
	case "token_limit":
		return types.LimitTokens
	case "turn_limit":
		return types.LimitTurns
	}
	return ""
}

// int64Field reads a JSON number field as *int64, nil when absent or not a number.
func int64Field(m map[string]any, key string) *int64 {
	f, ok := m[key].(float64)
	if !ok {
		return nil
	}
	n := int64(f)
	return &n
}

// float64Field reads a JSON number field as *float64, nil when absent or not a number.
func float64Field(m map[string]any, key string) *float64 {
	f, ok := m[key].(float64)
	if !ok {
		return nil
	}
	return &f
}
