// Package run keeps baton's run records: run ids, result.json files, listing, pruning
// and the per-worker parallel slots. State is plain files under the state directory
// ($XDG_STATE_HOME/baton, default ~/.local/state/baton).
package run

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	ID       string         `json:"id"`
	Mode     types.Mode     `json:"mode"` // explore | write | review
	Worker   string         `json:"worker"`
	Status   types.Status   `json:"status,omitempty"`
	Limit    string         `json:"limit,omitempty"` // the limit hit after reporting a status: time, tokens, turns
	Seconds  int            `json:"seconds,omitempty"`
	Exit     int            `json:"exit,omitempty"`
	Dir      string         `json:"dir,omitempty"`  // explore
	Repo     string         `json:"repo,omitempty"` // write
	Branch   string         `json:"branch,omitempty"`
	Worktree string         `json:"worktree,omitempty"`
	Base     string         `json:"base,omitempty"`
	Start    string         `json:"start,omitempty"`
	Commit   string         `json:"commit,omitempty"`
	Title    string         `json:"title,omitempty"`
	Linked   []string       `json:"linked,omitempty"`
	Files    []string       `json:"files,omitempty"`
	Diffstat string         `json:"diffstat,omitempty"`
	Ignored  []string       `json:"ignored,omitempty"` // write: gitignored paths in the worktree, which the diff can't show
	Usage    *adapter.Usage `json:"usage,omitempty"`
	Error    string         `json:"error,omitempty"`
	Spent    string         `json:"spent,omitempty"`  // types.SpentQuota | types.SpentRate: the worker's account was spent
	Report   string         `json:"report,omitempty"` // path of report.md
	Rounds   int            `json:"rounds,omitempty"`
	Created  float64        `json:"created,omitempty"` // unix seconds
	Applied  float64        `json:"applied,omitempty"`
	Cleaned  string         `json:"cleaned,omitempty"`
	Of       string         `json:"of,omitempty"`      // review: the reviewed run's id
	Verdict  types.Verdict  `json:"verdict,omitempty"` // review: ship | fix-first | rethink | unknown
	Reviews  []Review       `json:"reviews,omitempty"` // write: the reviews of this run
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

// UnmarshalJSON reads a record, including the old forms that marked the time limit:
// the status text "<status>, hit the time limit" and the separate hit_time_limit
// field both become that status with Limit set to "time", and "timed out" reads as
// StatusTimedOut. Writing always uses the new form: status and limit as separate
// fields.
func (r *Record) UnmarshalJSON(data []byte) error {
	type plain Record
	var v struct {
		plain
		Status       types.Status `json:"status,omitempty"`
		HitTimeLimit bool         `json:"hit_time_limit,omitempty"` // the old separate field
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*r = Record(v.plain)
	s := string(v.Status)
	if strings.HasSuffix(s, timeLimitSuffix) {
		r.Status = types.Status(strings.TrimSuffix(s, timeLimitSuffix))
		r.Limit = types.LimitTime
	} else {
		r.Status = v.Status
	}
	if r.Limit == "" && v.HitTimeLimit {
		r.Limit = types.LimitTime
	}
	return nil
}

// StatusText formats a status for display (list, the printed result): "<status>, hit
// the time limit" (or token/turn limit) when the run reported a status and then hit
// that limit, the status alone otherwise.
func StatusText(status types.Status, limit string) string {
	if limit != "" {
		switch status {
		case types.StatusDone, types.StatusPartial, types.StatusBlocked:
			var word string
			switch limit {
			case types.LimitTime:
				word = "time"
			case types.LimitTokens:
				word = "token"
			case types.LimitTurns:
				word = "turn"
			}
			if word != "" {
				return string(status) + ", hit the " + word + " limit"
			}
		case types.StatusTimedOut:
			// No STATUS line because a token or turn cap stopped it, not the clock: say
			// which, or the user raises --time-limit and hits the same cap again.
			switch limit {
			case types.LimitTokens:
				return string(status) + ", hit the token limit"
			case types.LimitTurns:
				return string(status) + ", hit the turn limit"
			}
		}
	}
	return string(status)
}

// RunsDir is the directory runs live in. It returns an error when the state directory
// cannot be determined (no HOME and no XDG_STATE_HOME), rather than a relative path.
func RunsDir() (string, error) {
	d, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "runs"), nil
}

// SlotsDir is the directory the parallel slot locks live in.
func SlotsDir() (string, error) {
	d, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "slots"), nil
}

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
	dir, err := RunsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for n := 1; n < 100; n++ {
		id := stem
		if n > 1 {
			id = fmt.Sprintf("%s-%d", stem, n)
		}
		err := os.Mkdir(filepath.Join(dir, id), 0o755)
		if err == nil {
			holdClaim(dir, id)
			return id, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate a run id")
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,79}$`)

// ValidID reports whether id is a run id: the pattern ClaimID enforces — a letter,
// digit or '_' first (so an id never starts with '-', which no command could address,
// or '.', which also rules out "." and ".."), then letters, digits, '.', '_' and '-', at
// most 80 characters — and, since a write run's branch is baton/<worker>/<id>, nothing
// git refuses in a branch name: no "..", no trailing '.', no ".lock" ending.
func ValidID(id string) bool {
	return idRE.MatchString(id) && !strings.Contains(id, "..") &&
		!strings.HasSuffix(id, ".") && !strings.HasSuffix(id, ".lock")
}

// ClaimID claims the requested id, or allocates a fresh one when none was requested.
// The claim is atomic: the id's directory is created with a single mkdir, so two
// concurrent claims of the same id cannot both succeed.
func ClaimID(requested, task string) (string, error) {
	if requested == "" {
		return NewID(task)
	}
	if !ValidID(requested) {
		return "", fmt.Errorf("--id must start with a letter, digit or '_', contain only letters, digits, '.', '_' and '-' (at most 80 characters), and not contain '..' or end in '.' or '.lock'")
	}
	dir, err := RunsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(dir, requested), 0o755); err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("run %s already exists", requested)
		}
		return "", err
	}
	holdClaim(dir, requested)
	return requested, nil
}

// claims are the run locks this process took when it claimed a run, by lock path. Each
// stays held until the process exits, however it exits, so another baton can tell a run
// still going from one whose baton died before saving a status (Alive). inUse is set
// while a LockRun in this process holds the run.
var (
	claimsMu sync.Mutex
	claims   = map[string]*claim{}
)

type claim struct {
	f     *os.File
	inUse bool
}

// holdClaim takes the new run's lock for the rest of this process. Failing to is not
// an error: the run then only reads as interrupted while it is still going.
func holdClaim(dir, id string) {
	path := filepath.Join(dir, id, "lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return
	}
	claimsMu.Lock()
	claims[path] = &claim{f: f}
	claimsMu.Unlock()
}

// Alive reports whether a baton process still holds the run: the one that claimed it,
// or a command working on it. A record with no status whose run is not alive was
// interrupted: its baton died before saving one.
func Alive(id string) bool {
	if !ValidID(id) {
		return false
	}
	dir, err := RunsDir()
	if err != nil {
		return false
	}
	path := filepath.Join(dir, id, "lock")
	claimsMu.Lock()
	_, mine := claims[path]
	claimsMu.Unlock()
	if mine {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// Load reads a run's result.json. The id is validated against the same pattern
// ClaimID enforces first, so an id like "../x" or "a/b" cannot reach outside the
// runs directory.
func Load(id string) (*Record, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("no run %q (see `baton list`)", id)
	}
	dir, err := RunsDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, id, "result.json"))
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
	runsDir, err := RunsDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(runsDir, r.ID)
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
	dir, err := RunsDir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []*Record
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name(), "result.json"))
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
// a day; a write run whose worktree still exists is never forgotten. Forgetting a write
// run deletes its branch in the repo too, when the repo still exists.
func Prune() {
	runsDir, err := RunsDir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return
	}
	cutoff := float64(time.Now().Unix()) - 14*86400
	dayAgo := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(runsDir, e.Name())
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
			// A write run that failed before its worktree was made has neither a
			// worktree nor a branch: nothing to keep.
			if r.Worktree != "" {
				if _, err := os.Stat(r.Worktree); err == nil {
					continue // the worktree still exists
				}
			}
			// The worktree is gone: forget the run and delete its branch in the repo
			// too, when the repo still exists, unless the user kept it on purpose
			// (`baton clean --keep-branch` records "worktree": the branch is theirs now).
			if r.Cleaned != "worktree" && r.Branch != "" {
				deleteBranch(r.Repo, r.Branch)
			}
		}
		os.RemoveAll(dir)
	}
}

// deleteBranch removes a forgotten write run's branch from its repo. It is best-effort:
// a repo or branch that is already gone is not an error, and Prune has no way to report
// one anyway.
func deleteBranch(repo, branch string) {
	if repo == "" || branch == "" {
		return
	}
	if _, err := os.Stat(repo); err != nil {
		return // the repo is gone
	}
	cmd := exec.Command("git", "-C", repo, "branch", "-q", "-D", branch)
	cmd.Run() // ignore the error: the branch may be gone already
}

// slotPoll and slotWait are how often the slot acquires poll and how long they wait
// before giving up. They are variables so tests can shorten them (this package's tests
// set them directly, other packages' tests use SetSlotTiming).
var (
	slotPoll = 5 * time.Second
	slotWait = 30 * time.Minute
)

// SetSlotTiming overrides slotPoll and slotWait and returns a function that restores
// them. It is for tests in other packages; production code never calls it.
func SetSlotTiming(poll, wait time.Duration) (restore func()) {
	oldPoll, oldWait := slotPoll, slotWait
	slotPoll, slotWait = poll, wait
	return func() { slotPoll, slotWait = oldPoll, oldWait }
}

// Lock is a held per-run lock; Release lets go of it.
type Lock struct {
	f     *os.File
	claim *claim // a run this process claimed: its lock stays held, only inUse clears
}

// Release releases the run lock.
func (l *Lock) Release() {
	if l.claim != nil {
		claimsMu.Lock()
		l.claim.inUse = false
		claimsMu.Unlock()
		return
	}
	l.f.Close()
}

// LockRun holds the exclusive lock on a run's lock file (runs/<id>/lock) for the calling
// command's whole duration. It fails at once when another baton command holds the run,
// rather than waiting: an apply during a running write --continue would otherwise apply
// half-finished edits and remove the worktree under the worker. An id that is not a
// run id, or a run that does not exist, gives the same error Load gives.
func LockRun(id string) (*Lock, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("no run %q (see `baton list`)", id)
	}
	dir, err := RunsDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id, "lock")
	claimsMu.Lock()
	if c, ok := claims[path]; ok {
		// Claimed by this process, which already holds the file lock: a second flock
		// on another descriptor would refuse its own holder.
		defer claimsMu.Unlock()
		if c.inUse {
			return nil, fmt.Errorf("run %s is busy (another baton command is using it)", id)
		}
		c.inUse = true
		return &Lock{claim: c}, nil
	}
	claimsMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no run %q (see `baton list`)", id)
		}
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("run %s is busy (another baton command is using it)", id)
	}
	return &Lock{f: f}, nil
}

// Slot is one held parallel slot; Release lets go of it.
type Slot struct{ f *os.File }

// Release releases the slot's lock. It is safe to call more than once: a command that
// picked a slot releases it when the run returns and again on its way out.
func (s *Slot) Release() {
	if s.f != nil {
		s.f.Close()
		s.f = nil
	}
}

// TrySlot makes one attempt at holding one of the worker's parallel slots; it returns
// nil, nil when every slot is busy.
func TrySlot(worker string, parallel int) (*Slot, error) {
	slotsDir, err := SlotsDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(slotsDir, worker)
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

// Acquire holds one of the worker's parallel slots, polling every slotPoll and giving
// up after slotWait.
func Acquire(worker string, parallel int) (*Slot, error) {
	deadline := time.Now().Add(slotWait)
	for {
		s, err := TrySlot(worker, parallel)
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

// AcquireAny holds one parallel slot among the workers, polling them in order every
// slotPoll and giving up after slotWait. It returns the index of the worker whose slot
// was taken and the slot itself; when no worker comes free in time the error names
// every worker it waited on.
func AcquireAny(workers []config.Worker) (int, *Slot, error) {
	deadline := time.Now().Add(slotWait)
	for {
		for i, w := range workers {
			s, err := TrySlot(w.Name, w.Parallel)
			if err != nil {
				return -1, nil, err
			}
			if s != nil {
				return i, s, nil
			}
		}
		if time.Now().After(deadline) {
			names := make([]string, len(workers))
			for i, w := range workers {
				names[i] = w.Name
			}
			return -1, nil, fmt.Errorf("every %s worker is busy; try later", strings.Join(names, ", "))
		}
		time.Sleep(slotPoll)
	}
}
