package adapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

// failedAgy runs agy's ParseOutcome on a failure whose error text is the given stderr
// text (no JSON stdout, exit 1).
func failedAgy(t *testing.T, stderrText string) Outcome {
	t.Helper()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(stderrText), 0o644); err != nil {
		t.Fatal(err)
	}
	return (agy{}).ParseOutcome(1, "not json\n", dir, stderr)
}

// TestAgySpentPatterns is milestone 6a: a failed outcome carrying each listed string
// sets Spent to the right value, and is never transient.
func TestAgySpentPatterns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"quota_exhausted", types.SpentQuota},
		{"individual quota reached", types.SpentQuota},
		{"out of ai credits", types.SpentQuota},
		{"credits balance is too low", types.SpentQuota},
		{"out of prepaid ai credits", types.SpentQuota},
		{"model rate limited", types.SpentRate},
		{"secondary rate limit", types.SpentRate},
		{"QUOTA_EXHAUSTED", types.SpentQuota}, // case-insensitive
		{"stream disconnected", ""},
	} {
		oc := failedAgy(t, tc.text)
		if oc.Status != types.StatusFailed {
			t.Errorf("%q: status %q, want failed", tc.text, oc.Status)
		}
		if oc.Spent != tc.want {
			t.Errorf("%q: spent %q, want %q", tc.text, oc.Spent, tc.want)
		}
		if oc.Spent != "" && oc.Transient {
			t.Errorf("%q: a spent outcome is never transient", tc.text)
		}
		if oc.ResetAt != 0 {
			t.Errorf("%q: agy names no reset time, ResetAt %v", tc.text, oc.ResetAt)
		}
	}
	// an overloaded server is transient, but a spent account wins: never transient
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	oc := (agy{}).ParseOutcome(1, `{"status":"ERROR","error":"HTTP 503: model rate limited"}`, dir, stderr)
	if oc.Spent != types.SpentRate || oc.Transient {
		t.Errorf("503 + rate limited: spent %q transient %v, want rate and not transient", oc.Spent, oc.Transient)
	}
}

// TestAgySpentOnlyFromFailureText is milestone 6a: a successful outcome whose report
// mentions "rate limit" and "usage limit reached" sets nothing.
func TestAgySpentOnlyFromFailureText(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout := `{"status":"SUCCESS","response":"Reviewing the rate limit handling: the usage limit reached branch looks right.\nSTATUS: done"}`
	oc := (agy{}).ParseOutcome(0, stdout, dir, stderr)
	if oc.Status != types.StatusDone {
		t.Errorf("status %q, want done", oc.Status)
	}
	if oc.Spent != "" || oc.ResetAt != 0 || oc.Error != "" {
		t.Errorf("successful outcome sets spent state: spent %q resetAt %v error %q", oc.Spent, oc.ResetAt, oc.Error)
	}
}
