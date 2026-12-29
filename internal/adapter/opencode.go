package adapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// opencode is the opencode CLI adapter (opencode run).
type opencode struct{}

func init() { register("opencode", opencode{}) }

func (opencode) Name() string { return "opencode" }

// Budgets is opencode's budget flags: it has no turn or token limit flags, so both
// are ignored (the time limit is baton's own).
func (opencode) Budgets() (bool, bool) { return false, false }

// Argv builds the opencode argv for a run; the prompt goes on stdin. --standalone runs a
// private server instead of the user's background service, --format json puts the event
// lines on stdout, and --auto approves tool calls: baton's bubblewrap is the sandbox,
// not opencode's own permissions. Read-only runs add --agent plan, opencode's built-in
// read-only agent; bubblewrap is what actually enforces read-only. The model is
// provider/model as opencode takes it (-m). Thinking is ignored: opencode puts variants
// in the model name (provider/model#variant), so set it in the worker's model. MaxTurns
// and MaxTokens have no flags and are ignored; the time limit is baton's. opencode works
// in the process's working directory, which the sandbox sets to the run's workdir, and
// every directory bubblewrap leaves readable needs no flag, so AddDirs add nothing. The
// worker's extra Args go last.
func (opencode) Argv(r Run) ([]string, bool) {
	argv := []string{"run", "--standalone", "--format", "json", "--auto"}
	if r.ReadOnly {
		argv = append(argv, "--agent", "plan")
	}
	if r.Model != "" {
		argv = append(argv, "-m", r.Model)
	}
	return append(argv, r.Args...), true
}

// Lead starts opencode interactively as the lead (no run subcommand): opencode takes
// instructions from its config, so the guide file is named in OPENCODE_CONFIG_CONTENT
// rather than in argv. Thinking is ignored, as in Argv: opencode puts variants in the
// model name.
func (opencode) Lead(l LeadRun) ([]string, map[string]string, error) {
	var argv []string
	if l.Model != "" {
		argv = append(argv, "-m", l.Model)
	}
	argv = append(argv, l.Args...)
	content, err := json.Marshal(struct {
		Instructions []string `json:"instructions"`
	}{Instructions: []string{l.GuideFile}})
	if err != nil {
		return nil, nil, err
	}
	return argv, map[string]string{"OPENCODE_CONFIG_CONTENT": string(content)}, nil
}

// Sandbox gives opencode its data directory writable at the same path: its sessions
// database lives in $XDG_DATA_HOME/opencode (~/.local/share/opencode), created here when
// missing (the sandbox's read-only filesystem could not create it). opencode also
// creates $XDG_STATE_HOME/opencode and $XDG_CONFIG_HOME/opencode at start and exits when
// it cannot, so those are created here too; they stay read-only. Its package cache must not
// be writable — a worker could plant code the user's own opencode runs later — so
// XDG_CACHE_HOME points at a directory under the run's export dir, created here, and the
// user's own opencode cache is mounted read-only at <cache>/opencode when it exists:
// the run reads the existing cache and its own writes stay in the run's directory.
func (opencode) Sandbox(r Run) (Needs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Needs{}, err
	}
	dataDir := filepath.Join(xdgDir("XDG_DATA_HOME", home, ".local/share"), "opencode")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return Needs{}, err
	}
	// opencode creates its config dir at start and exits when it cannot (the sandbox is
	// read-only there), so it is created here; it stays read-only.
	configDir := filepath.Join(xdgDir("XDG_CONFIG_HOME", home, ".config"), "opencode")
	// The state dir is the run's own: the user's holds service.json, the address and
	// password of the user's background opencode, which runs commands outside the sandbox
	// for whoever has them. opencode also keeps its locks there, so it must be writable.
	cacheDir, stateDir := filepath.Join(r.OutputDir, "cache"), filepath.Join(r.OutputDir, "state")
	for _, d := range []string{configDir, cacheDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return Needs{}, err
		}
	}
	needs := Needs{
		RO:  []string{configDir, filepath.Join(home, ".opencode")},
		RW:  []string{dataDir},
		Env: map[string]string{"XDG_CACHE_HOME": cacheDir, "XDG_STATE_HOME": stateDir},
	}
	// The service's settings can hold a password of the user's choosing: an empty one is
	// mounted over them.
	settings, err := filepath.Glob(filepath.Join(configDir, "service*.json"))
	if err != nil {
		return Needs{}, err
	}
	for _, f := range settings {
		empty := filepath.Join(r.OutputDir, "service.json")
		if err := os.WriteFile(empty, []byte("{}\n"), 0o644); err != nil {
			return Needs{}, err
		}
		needs.Mounts = append(needs.Mounts, Mount{Src: empty, Dst: f})
	}
	userCache := filepath.Join(xdgDir("XDG_CACHE_HOME", home, ".cache"), "opencode")
	if _, err := os.Stat(userCache); err == nil {
		needs.Mounts = append(needs.Mounts, Mount{Src: userCache, Dst: filepath.Join(cacheDir, "opencode")})
	}
	return needs, nil
}

// opencodeEvent is one JSON line of `opencode run --format json` stdout. Only the fields
// baton reads are decoded; unknown events and fields are ignored.
type opencodeEvent struct {
	Type  string          `json:"type"`
	Error json.RawMessage `json:"error"`
	Part  *opencodePart   `json:"part"`
}

// opencodePart is the part object of an event: a text part carries text, a step-finish
// part carries reason, cost and tokens.
type opencodePart struct {
	ID        string          `json:"id"`
	MessageID string          `json:"messageID"`
	Text      string          `json:"text"`
	Reason    string          `json:"reason"`
	Cost      *float64        `json:"cost"`
	Tokens    *opencodeTokens `json:"tokens"`
}

// opencodeTokens is the tokens object of a step-finish part.
type opencodeTokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// ParseOutcome reads an opencode run's outcome from the JSON lines on stdout. The report
// is the text parts of the last message that has any, in the order they first arrived,
// separated by blank lines (each text event carries its whole part, as opencode 2.6.4
// emits it; a part sent again replaces its earlier text), and the status comes from its STATUS line, as with
// the other adapters. The run failed when an error event arrived, no step_finish was
// seen, or the exit code is non-zero; the error is then those messages plus the last 5
// stderr lines, as for codex. The usage sums over all step_finish events: input tokens
// include the cache reads, output tokens include the reasoning tokens, cost sums the
// reported costs, and the stop reason is the last step_finish's. A failure message naming
// an overloaded server (500, 502, 503, 529) is transient; a failure whose text names a
// spent account (quota or rate limit, 429 included) is recorded in Spent, with the
// relative reset time when the text names one, and is never transient — the same rule
// as codex.
func (opencode) ParseOutcome(code int, stdout, outputDir, stderrLog string) Outcome {
	var oc Outcome
	var failures []string
	parts := map[string][]string{}  // messageID -> its text part ids, in first-arrival order
	partText := map[string]string{} // part id -> its latest text
	var order []string              // messageIDs in the order their first text part arrived
	var in, cached, out int64
	var cost float64
	var sawTokens, sawCost bool
	var stopReason string
	sawFinish := false
	failed := code != 0
	for _, line := range strings.Split(stdout, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e opencodeEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			continue // not a JSON line: skipped, leniently
		}
		switch e.Type {
		case "text":
			if e.Part == nil {
				continue
			}
			id := e.Part.MessageID
			if _, ok := parts[id]; !ok {
				order = append(order, id)
			}
			// A part without an id is its own part.
			pid := e.Part.ID
			if pid == "" {
				pid = fmt.Sprintf("%s#%d", id, len(parts[id]))
			}
			if _, ok := partText[pid]; !ok {
				parts[id] = append(parts[id], pid)
			}
			partText[pid] = e.Part.Text
		case "step_finish":
			sawFinish = true
			if e.Part == nil {
				continue
			}
			if t := e.Part.Tokens; t != nil {
				sawTokens = true
				in += t.Input + t.Cache.Read
				cached += t.Cache.Read
				out += t.Output + t.Reasoning
			}
			if e.Part.Cost != nil {
				sawCost = true
				cost += *e.Part.Cost
			}
			stopReason = e.Part.Reason // the last step_finish wins
		case "error":
			failed = true
			failures = append(failures, opencodeErrorMessage(e.Error))
		}
	}
	if !sawFinish {
		failed = true
	}
	for i := len(order) - 1; i >= 0; i-- {
		if ids := parts[order[i]]; len(ids) > 0 {
			texts := make([]string, 0, len(ids))
			for _, pid := range ids {
				if s := strings.TrimSpace(partText[pid]); s != "" {
					texts = append(texts, s)
				}
			}
			oc.Report = strings.Join(texts, "\n\n")
			break
		}
	}
	if sawFinish {
		u := &Usage{StopReason: stopReason}
		if sawTokens {
			u.InputTokens = &in
			u.CachedInputTokens = &cached
			u.OutputTokens = &out
		}
		if sawCost {
			u.CostUSD = &cost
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
	detectSpent(&oc, opencodeSpentPatterns)
	if oc.Spent != "" {
		oc.ResetAt = opencodeResetAt(oc.Error, time.Now())
	}
	return oc
}

// opencodeErrorMessage renders an error event's error field as the failure message: its
// message string when it carries one (error.message or error.data.message), a plain
// string as itself, anything else as compact JSON.
func opencodeErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
		Data    *struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.Message != "" {
			return obj.Message
		}
		if obj.Data != nil && obj.Data.Message != "" {
			return obj.Data.Message
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err == nil {
		return buf.String()
	}
	return string(raw)
}

// xdgDir is the XDG base directory named by env, or home/def when env is unset or not
// absolute (as the XDG spec says to ignore a relative path).
func xdgDir(env, home, def string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return d
	}
	return filepath.Join(home, def)
}
