package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

// watchWidth is the most a frame row occupies, in columns (runes: the frame's ·
// and ▸ are one column each). A longer log line or error is cut to fit.
const watchWidth = 100

// cmdWatch prints a live view of the workers, for a second terminal: the running
// runs and the recent finished ones, redrawn every --interval seconds until Ctrl-C
// (which just kills the process). --once prints one frame and exits. The screen is
// cleared before each frame only in a live view on a terminal: --once and a
// redirected stdout get no escape codes at all.
func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("baton watch", flag.ContinueOnError)
	once := fs.Bool("once", false, "print one frame and exit")
	interval := fs.Int("interval", 2, "seconds between redraws")
	if err := flags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{"watch takes no arguments"}
	}
	if *interval < 1 {
		return usageError{"--interval must be at least 1 second"}
	}
	live := !*once && stdoutIsTerminal()
	for {
		if live {
			fmt.Print("\033[H\033[2J")
		}
		fmt.Print(watchFrame(time.Now()))
		if *once {
			return nil
		}
		time.Sleep(time.Duration(*interval) * time.Second)
	}
}

// stdoutIsTerminal reports whether stdout is a character device, as opposed to a
// pipe or a file.
func stdoutIsTerminal() bool {
	info, err := os.Stdout.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// watchFrame is one frame of the watch view: the header with the number of running
// runs and the clock, then the runs still going (records with no status yet) newest
// first, then the last 5 finished runs newest first.
func watchFrame(now time.Time) string {
	runsDir, err := run.RunsDir()
	if err != nil {
		runsDir = ""
	}
	var running, finished []*run.Record
	for _, r := range run.List() {
		switch {
		case r.Status == "" && run.Alive(r.ID):
			running = append(running, r)
		case r.Status == "":
			v := *r
			v.Status = types.StatusInterrupted
			finished = append(finished, &v)
		default:
			finished = append(finished, r)
		}
	}
	// run.List is oldest first; the frame shows newest first.
	slices.Reverse(running)
	slices.Reverse(finished)
	if len(finished) > 5 {
		finished = finished[:5]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "baton · %d running · %s\n", len(running), now.Format("15:04:05"))
	if len(running) == 0 && len(finished) == 0 {
		b.WriteString("\nnothing has run yet\n")
		return b.String()
	}
	if len(running) > 0 {
		b.WriteString("\nRUNNING\n")
		for _, r := range running {
			b.WriteString(watchRunningRow(r, now, runsDir))
			b.WriteByte('\n')
		}
	}
	if len(finished) > 0 {
		b.WriteString("\nRECENT\n")
		for _, r := range finished {
			b.WriteString(watchRecentRow(r))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// watchRunningRow is one RUNNING row: id, mode, worker, the elapsed time since the
// run was created, and the last line of the run's newest log — its text field when
// the line is a JSON event, "(no output yet)" when there is no log line yet.
func watchRunningRow(r *run.Record, now time.Time, runsDir string) string {
	elapsed := int(now.Sub(unixFloat(r.Created)).Seconds())
	head := fmt.Sprintf("  %s  %s  %s  %s", r.ID, r.Mode, r.Worker, formatSeconds(elapsed))
	text := "(no output yet)"
	if runsDir != "" {
		if line := lastLogLine(filepath.Join(runsDir, r.ID)); line != "" {
			text = line
		}
	}
	// The log line goes on its own line: run ids are long, and the line is what changes.
	return fitRow("", head) + "\n" + fitRow("      ▸ ", text)
}

// watchRecentRow is one RECENT row: id, mode, worker, the status text (with the
// limit hit, if any), the running seconds, the finish time (Created + Seconds), and
// for a failed run the first line of its error. A review shows its verdict instead of
// its status, as list does.
func watchRecentRow(r *run.Record) string {
	finish := unixFloat(r.Created).Add(time.Duration(r.Seconds) * time.Second)
	status := run.StatusText(r.Status, r.Limit)
	if r.Mode == types.ModeReview && r.Verdict != "" {
		status = string(r.Verdict)
	}
	row := fitRow("", fmt.Sprintf("  %s  %s  %s  %s  %s  %s",
		r.ID, r.Mode, r.Worker, status, formatSeconds(r.Seconds), finish.Format("15:04")))
	if r.Status == types.StatusFailed {
		if line := firstLine(r.Error); line != "" {
			return row + "\n" + fitRow("      ", line)
		}
	}
	return row
}

// formatSeconds is a count of seconds as the frame shows durations: 12s, 2m14s,
// 1h02m (hours and minutes past an hour, minutes and seconds past a minute).
func formatSeconds(n int) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n < 60:
		return fmt.Sprintf("%ds", n)
	case n < 3600:
		return fmt.Sprintf("%dm%02ds", n/60, n%60)
	default:
		return fmt.Sprintf("%dh%02dm", n/3600, n%3600/60)
	}
}

// unixFloat is a record's float64 unix seconds (Created) as a time.Time.
func unixFloat(f float64) time.Time {
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9))
}

// firstLine is s's first line, trimmed.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

// fitRow joins prefix and text into one row of at most watchWidth columns, cutting
// the text (or, for a prefix already too long, the whole row).
func fitRow(prefix, text string) string {
	p := []rune(prefix)
	if len(p) >= watchWidth {
		return string(p[:watchWidth])
	}
	t := []rune(text)
	if keep := watchWidth - len(p); len(t) > keep {
		t = t[:keep]
	}
	return prefix + string(t)
}

// logFileName reports whether name is a worker log of a run dir: stdout-*.log or
// stderr-*.log.
func logFileName(name string) bool {
	for _, p := range []string{"stdout-", "stderr-"} {
		if strings.HasPrefix(name, p) && strings.HasSuffix(name, ".log") {
			return true
		}
	}
	return false
}

// lastLogLine is the last non-empty line of the newest log file in the run's
// directory (stdout-*.log or stderr-*.log, whichever was modified last), trimmed,
// with a JSON event line shown as its most useful text field. It returns "" when
// there is no log or no output in it yet.
func lastLogLine(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var newest string
	var newestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !logFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if newest == "" || info.ModTime().After(newestMod) {
			newest = filepath.Join(dir, e.Name())
			newestMod = info.ModTime()
		}
	}
	if newest == "" {
		return ""
	}
	data, err := os.ReadFile(newest)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return strings.TrimSpace(eventText(line))
		}
	}
	return ""
}

// eventText shows a JSON event line as its most useful text field: one of text,
// message, result, response, at the top level or under part/item (codex nests its
// agent message's text under item, opencode its text parts under part). A field
// that holds no text, or a line that is not a JSON object, shows as the raw line.
// Newlines in the field become spaces: a row is one line.
func eventText(line string) string {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil || obj == nil {
		return line
	}
	containers := []map[string]any{obj}
	for _, nest := range []string{"part", "item"} {
		if m, ok := obj[nest].(map[string]any); ok {
			containers = append(containers, m)
		}
	}
	oneLine := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")
	for _, key := range []string{"text", "message", "result", "response"} {
		for _, c := range containers {
			if s, ok := c[key].(string); ok && strings.TrimSpace(s) != "" {
				return oneLine.Replace(s)
			}
		}
	}
	// A command or tool call (codex's command_execution item, opencode's tool part).
	for _, c := range containers {
		if s, ok := c["command"].(string); ok && strings.TrimSpace(s) != "" {
			return "$ " + oneLine.Replace(s)
		}
		if s, ok := c["tool"].(string); ok && s != "" {
			return "tool: " + s
		}
	}
	// Any other event: its type, not a wall of JSON.
	if s, ok := obj["type"].(string); ok && s != "" {
		return "(" + s + ")"
	}
	return line
}
