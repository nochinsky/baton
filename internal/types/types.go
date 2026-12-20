// Package types defines baton's typed vocabularies: a run's mode, its status and a
// review's verdict, as named constants so a typo is a compile error and every place
// that handles them is easy to find. They live in their own package, not in
// internal/run, because run imports adapter (for Usage) and adapter.Outcome must
// carry the same Status type — internal/run would be an import cycle.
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

// Status is a run's status. The time limit is not part of the status text: a run that
// reported a status and then hit the limit keeps that status and is marked separately
// (Record.HitTimeLimit, Outcome.HitTimeLimit); a run with no STATUS line that hit the
// limit is StatusTimedOut.
type Status string

const (
	StatusDone     Status = "done"
	StatusPartial  Status = "partial"
	StatusBlocked  Status = "blocked"
	StatusFailed   Status = "failed"
	StatusUnknown  Status = "unknown"
	StatusTimedOut Status = "timed out"
)

// Valid reports whether s is one of the named statuses.
func (s Status) Valid() bool {
	switch s {
	case StatusDone, StatusPartial, StatusBlocked, StatusFailed, StatusUnknown, StatusTimedOut:
		return true
	}
	return false
}

// WithTimeLimit applies the time-limit rule to a status: a status the report stated
// (done, partial or blocked) is kept and the second return value reports that the run
// hit the time limit after reporting it; anything else — no STATUS line — becomes
// StatusTimedOut.
func (s Status) WithTimeLimit() (Status, bool) {
	switch s {
	case StatusDone, StatusPartial, StatusBlocked:
		return s, true
	}
	return StatusTimedOut, false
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
