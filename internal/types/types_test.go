package types

import "testing"

func TestModeValid(t *testing.T) {
	for _, m := range []Mode{ModeExplore, ModeWrite, ModeReview} {
		if !m.Valid() {
			t.Errorf("%q should be valid", m)
		}
	}
	for _, m := range []Mode{"", "explore-ish", "Write", "done"} {
		if m.Valid() {
			t.Errorf("%q should not be valid", m)
		}
	}
}

func TestStatusValid(t *testing.T) {
	for _, s := range []Status{StatusDone, StatusPartial, StatusBlocked, StatusFailed, StatusUnknown, StatusTimedOut} {
		if !s.Valid() {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []Status{"", "done, hit the time limit", "done-ish", "Done"} {
		if s.Valid() {
			t.Errorf("%q should not be valid", s)
		}
	}
}

func TestStatusWithTimeLimit(t *testing.T) {
	for _, c := range []struct {
		in      Status
		want    Status
		wantHit bool
	}{
		{StatusDone, StatusDone, true},
		{StatusPartial, StatusPartial, true},
		{StatusBlocked, StatusBlocked, true},
		{StatusFailed, StatusTimedOut, false},
		{StatusUnknown, StatusTimedOut, false},
		{StatusTimedOut, StatusTimedOut, false},
		{"", StatusTimedOut, false},
	} {
		got, hit := c.in.WithTimeLimit()
		if got != c.want || hit != c.wantHit {
			t.Errorf("%q.WithTimeLimit() = %q, %v; want %q, %v", c.in, got, hit, c.want, c.wantHit)
		}
	}
}

func TestVerdictValid(t *testing.T) {
	for _, v := range []Verdict{VerdictShip, VerdictFixFirst, VerdictRethink, VerdictUnknown} {
		if !v.Valid() {
			t.Errorf("%q should be valid", v)
		}
	}
	for _, v := range []Verdict{"", "fix first", "shipit", "Ship"} {
		if v.Valid() {
			t.Errorf("%q should not be valid", v)
		}
	}
}
