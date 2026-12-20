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

func TestStatusWithLimit(t *testing.T) {
	for _, c := range []struct {
		in   Status
		want Status
	}{
		{StatusDone, StatusDone},
		{StatusPartial, StatusPartial},
		{StatusBlocked, StatusBlocked},
		{StatusFailed, StatusTimedOut},
		{StatusUnknown, StatusTimedOut},
		{StatusTimedOut, StatusTimedOut},
		{"", StatusTimedOut},
	} {
		if got := c.in.WithLimit(); got != c.want {
			t.Errorf("%q.WithLimit() = %q; want %q", c.in, got, c.want)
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
