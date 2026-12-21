// Package types defines baton's typed vocabularies: a run's mode, its status, a
// review's verdict and how a worker's account is spent, as named constants so a typo
// is a compile error and every place that handles them is easy to find. They live in
// their own package, not in internal/run, because run imports adapter (for Usage) and
// adapter.Outcome must carry the same Status type — internal/run would be an import
// cycle.
package types

// Mode is a run's mode.
type Mode string

const (
	ModeExplore Mode = "explore"
	ModeWrite   Mode = "write"
	ModeReview  Mode = "review"
)

// Valid reports whether m is one of the named modes.
func (m Mode) Valid() bool {
	switch m {
	case ModeExplore, ModeWrite, ModeReview:
		return true
	}
	return false
}

// Status is a run's status. A limit is not part of the status text: a run that
// reported a status and then hit a limit keeps that status and the limit is recorded
// separately (Record.Limit, Outcome.Limit); a run with no STATUS line that hit a limit
// is StatusTimedOut.
type Status string

const (
	StatusDone     Status = "done"
	StatusPartial  Status = "partial"
	StatusBlocked  Status = "blocked"
	StatusFailed   Status = "failed"
	StatusUnknown  Status = "unknown"
	StatusTimedOut Status = "timed out"
	// StatusRunning is display-only: a record with no status yet — the initial
	// record saved at claim time, while the run is still going — reads as running
	// in list and show. It is never written to a record.
	StatusRunning Status = "running"
	// StatusInterrupted is display-only too: a record with no status whose baton is no
	// longer running (killed while it waited for a slot, or by SIGKILL).
	StatusInterrupted Status = "interrupted"
)

// The limits a run can hit, as Record.Limit and Outcome.Limit record them: the time
// limit (baton's own or the CLI's), the token limit and the turn limit.
const (
	LimitTime   = "time"
	LimitTokens = "tokens"
	LimitTurns  = "turns"
)

// The ways a worker's account can be spent, as Outcome.Spent and Record.Spent record
// them: the plan/usage limit or credits (quota) or a rate limit (rate, retry soon).
const (
	SpentQuota = "quota"
	SpentRate  = "rate"
)

// Valid reports whether s is one of the recorded statuses (StatusRunning is
// display-only and never recorded).
func (s Status) Valid() bool {
	switch s {
	case StatusDone, StatusPartial, StatusBlocked, StatusFailed, StatusUnknown, StatusTimedOut:
		return true
	}
	return false
}

// WithLimit applies the limit rule to a status: a status the report stated (done,
// partial or blocked) is kept — the run hit a limit after reporting it, and which
// limit is recorded separately (Record.Limit, Outcome.Limit); anything else — no
// STATUS line — becomes StatusTimedOut.
func (s Status) WithLimit() Status {
	switch s {
	case StatusDone, StatusPartial, StatusBlocked:
		return s
	}
	return StatusTimedOut
}

// Verdict is a review's verdict.
type Verdict string

const (
	VerdictShip     Verdict = "ship"
	VerdictFixFirst Verdict = "fix-first"
	VerdictRethink  Verdict = "rethink"
	VerdictUnknown  Verdict = "unknown"
)

// Valid reports whether v is one of the named verdicts.
func (v Verdict) Valid() bool {
	switch v {
	case VerdictShip, VerdictFixFirst, VerdictRethink, VerdictUnknown:
		return true
	}
	return false
}
