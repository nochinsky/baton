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
		RW:  []string{dir},
		Env: map[string]string{"VIBE_SESSION_LOGGING__ENABLED": "false"},
		Bus: true,
	}, nil
}

// ParseOutcome reads a vibe run's outcome, as vibe-task's run_vibe computed it: the
// report is stdout trimmed; the status comes from the last STATUS line, else from the
// exit code (3 is vibe's time limit) and whether the report is empty; the usage comes
// from export.json files under outputDir; on failure the error is the last 5 lines of
// the stderr log, and a stderr naming the OS keyring timeout marks the failure
// transient.
func (vibe) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	report := strings.TrimSpace(stdout)
	status, hasStatus := reportStatus(report)
	if !hasStatus {
		switch {
		case code != 0 && code != 3, report == "":
			status = types.StatusFailed
		default:
			status = types.StatusUnknown
		}
	}
	oc := Outcome{Report: report, Status: status}
	if code == 3 {
		// Vibe's own time limit: a reported status is kept and the limit recorded
		// separately; no STATUS line means the run timed out.
		oc.Status, oc.HitTimeLimit = oc.Status.WithTimeLimit()
	}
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
		oc.Usage = usage
		return nil
	})
	if oc.Status == types.StatusFailed {
		text := stderrText(stderrLog)
		// Vibe's message when the OS keyring times out on sign-in; the run is
		// worth one retry. It counts anywhere in stderr, not just the tail.
		oc.Transient = strings.Contains(text, "keyring has not answered")
		oc.Error = tailLines(text, 5)
	}
	return oc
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
