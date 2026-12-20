// Package run keeps baton's run records: run ids, result.json files, listing, pruning
// and the per-worker parallel slots. State is plain files under the state directory
// ($XDG_STATE_HOME/baton, default ~/.local/state/baton).
package run

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/types"
)

// Record is one run's result.json. The json keys are vibe-task's res dict keys, so
// records written by older bats still load. Usage lives in the adapter package:
// adapter cannot import run (run imports config, which imports adapter).
type Record struct {
	ID           string         `json:"id"`
	Mode         types.Mode     `json:"mode"` // explore | write | review
	Worker       string         `json:"worker"`
	Status       types.Status   `json:"status,omitempty"`
	HitTimeLimit bool           `json:"hit_time_limit,omitempty"` // hit the limit after reporting a status
	Seconds      int            `json:"seconds,omitempty"`
	Exit         int            `json:"exit,omitempty"`
	Dir          string         `json:"dir,omitempty"`  // explore
	Repo         string         `json:"repo,omitempty"` // write
	Branch       string         `json:"branch,omitempty"`
	Worktree     string         `json:"worktree,omitempty"`
	Base         string         `json:"base,omitempty"`
	Start        string         `json:"start,omitempty"`
	Commit       string         `json:"commit,omitempty"`
	Title        string         `json:"title,omitempty"`
	Linked       []string       `json:"linked,omitempty"`
	Files        []string       `json:"files,omitempty"`
	Diffstat     string         `json:"diffstat,omitempty"`
	Usage        *adapter.Usage `json:"usage,omitempty"`
	Error        string         `json:"error,omitempty"`
	Report       string         `json:"report,omitempty"` // path of report.md
	Rounds       int            `json:"rounds,omitempty"`
	Created      float64        `json:"created,omitempty"` // unix seconds
	Applied      float64        `json:"applied,omitempty"`
	Cleaned      string         `json:"cleaned,omitempty"`
	Of           string         `json:"of,omitempty"`      // review: the reviewed run's id
	Verdict      types.Verdict  `json:"verdict,omitempty"` // review: ship | fix-first | rethink | unknown
	Reviews      []Review       `json:"reviews,omitempty"` // write: the reviews of this run
}

// Review is one review of a write run, as appended to the author's record.
type Review struct {
	ID      string        `json:"id"`
	By      string        `json:"by"`
	Verdict types.Verdict `json:"verdict"`
}

// timeLimitSuffix is how records written by an older baton marked a run that hit the
// time limit after reporting a status: the status text ended with this suffix.
const timeLimitSuffix = ", hit the time limit"

// UnmarshalJSON reads a record, including the old form that wrote the time limit into
// the status text: "<status>, hit the time limit" becomes that status with
// HitTimeLimit set, and "timed out" reads as StatusTimedOut. Writing always uses the
// new form: status and hit_time_limit as separate fields.
func (r *Record) UnmarshalJSON(data []byte) error {
	type plain Record
	var v struct {
		plain
		Status types.Status `json:"status,omitempty"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*r = Record(v.plain)
	s := string(v.Status)
	if strings.HasSuffix(s, timeLimitSuffix) {
		r.Status = types.Status(strings.TrimSuffix(s, timeLimitSuffix))
		r.HitTimeLimit = true
	} else {
		r.Status = v.Status
	}
	return nil
}

// StatusText formats a status for display (list, the printed result): "<status>, hit
// the time limit" when the run reported a status and then hit the time limit, the
// status alone otherwise.
func StatusText(status types.Status, hitTimeLimit bool) string {
	if hitTimeLimit {
		switch status {
		case types.StatusDone, types.StatusPartial, types.StatusBlocked:
			return string(status) + timeLimitSuffix
		}
	}
	return string(status)
}

// RunsDir is the directory runs live in.
func RunsDir() string { return filepath.Join(config.StateDir(), "runs") }

// SlotsDir is the directory the parallel slot locks live in.
func SlotsDir() string { return filepath.Join(config.StateDir(), "slots") }

var slugRE = regexp.MustCompile(`[a-z0-9]+`)

// slug makes the id's word stem from the task's first line, as vibe-task's slug did.
func slug(text string) string {
	words := slugRE.FindAllString(strings.ToLower(text), 6)
	s := strings.Join(words, "-")
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		s = "task"
	}
	return s
}

// FirstLine is the task's first non-blank line, stripped of leading '#' and spaces; it
// is the run's title and the id's slug source.
func FirstLine(task string) string {
	for _, l := range strings.Split(task, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		return strings.TrimSpace(strings.Trim(l, "# "))
	}
	return "task"
}

// NewID allocates a fresh run id, MMDD-HHMMSS-slug, claiming it by creating its directory
// so parallel launches can't collide.
func NewID(task string) (string, error) {
	stem := time.Now().Format("0102-150405") + "-" + slug(FirstLine(task))
	if err := os.MkdirAll(RunsDir(), 0o755); err != nil {
		return "", err
	}
	for n := 1; n < 100; n++ {
		id := stem
		if n > 1 {
			id = fmt.Sprintf("%s-%d", stem, n)
		}
		err := os.Mkdir(filepath.Join(RunsDir(), id), 0o755)
		if err == nil {
			return id, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate a run id")
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

// ClaimID claims the requested id, or allocates a fresh one when none was requested.
// The claim is atomic: the id's directory is created with a single mkdir, so two
// concurrent claims of the same id cannot both succeed.
func ClaimID(requested, task string) (string, error) {
	if requested == "" {
		return NewID(task)
	}
	if !idRE.MatchString(requested) {
		return "", fmt.Errorf("--id may only contain letters, digits, '.', '_' and '-'")
	}
	if err := os.MkdirAll(RunsDir(), 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(RunsDir(), requested), 0o755); err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("run %s already exists", requested)
		}
		return "", err
	}
	return requested, nil
}

// Load reads a run's result.json.
func Load(id string) (*Record, error) {
	data, err := os.ReadFile(filepath.Join(RunsDir(), id, "result.json"))
	if err != nil {
		return nil, fmt.Errorf("no run %q (see `baton list`)", id)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("run %q: bad result.json: %v", id, err)
	}
	return &r, nil
}

// Save writes a run's result.json atomically (tmp file + rename).
func Save(r *Record) error {
	dir := filepath.Join(RunsDir(), r.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	// A unique temp file in the run dir: a stale tmp file from a killed baton (or
	// another baton saving the same run) cannot collide with it.
	tmp, err := os.CreateTemp(dir, "result.json.tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// CreateTemp makes the file 0600; result.json has always been 0644.
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "result.json"))
}

// List returns the runs' records, sorted by creation time and then id, skipping
// unreadable ones. Ids are MMDD-… and do not sort across a year boundary, so the sort
// key is Created, not the id; the id breaks ties between equal timestamps.
func List() []*Record {
	entries, err := os.ReadDir(RunsDir())
	if err != nil {
		return nil
	}
	var out []*Record
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(RunsDir(), e.Name(), "result.json"))
		if err != nil {
			continue
		}
		var r Record
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		out = append(out, &r)
	}
	slices.SortFunc(out, func(a, b *Record) int {
		if c := cmp.Compare(a.Created, b.Created); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// Prune forgets finished runs after 14 days and interrupted ones (no result.json) after
// a day; a write run whose worktree still exists is never forgotten.
func Prune() {
	entries, err := os.ReadDir(RunsDir())
	if err != nil {
		return
	}
	cutoff := float64(time.Now().Unix()) - 14*86400
	dayAgo := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(RunsDir(), e.Name())
		data, err := os.ReadFile(filepath.Join(dir, "result.json"))
		if err != nil {
			// No result.json: interrupted before it saved anything; forget it after a day.
			if info, ierr := e.Info(); ierr == nil && info.ModTime().Before(dayAgo) {
				os.RemoveAll(dir)
			}
			continue
		}
		var r Record
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		if r.Mode == "" {
			continue
		}
		if r.Created >= cutoff {
			continue
		}
		if r.Mode == types.ModeWrite {
			if r.Worktree == "" {
				continue
			}
			if _, err := os.Stat(r.Worktree); err == nil {
				continue // the worktree still exists
			}
		}
		os.RemoveAll(dir)
	}
}

const (
	slotPoll = 5 * time.Second
	slotWait = 30 * time.Minute
)

// Slot is one held parallel slot; Release lets go of it.
type Slot struct{ f *os.File }

// Release releases the slot's lock.
func (s *Slot) Release() { s.f.Close() }

// trySlot makes one attempt at holding one of the worker's parallel slots; it returns
// nil, nil when every slot is busy.
func trySlot(worker string, parallel int) (*Slot, error) {
	dir := filepath.Join(SlotsDir(), worker)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for i := 0; i < parallel; i++ {
		f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(i)), os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return &Slot{f: f}, nil
		}
		f.Close()
	}
	return nil, nil
}

// Acquire holds one of the worker's parallel slots, polling every 5s and giving up after
// 30 minutes.
func Acquire(worker string, parallel int) (*Slot, error) {
	deadline := time.Now().Add(slotWait)
	for {
		s, err := trySlot(worker, parallel)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%d %s workers busy for %ds; try later", parallel, worker, int(slotWait/time.Second))
		}
		time.Sleep(slotPoll)
	}
}
