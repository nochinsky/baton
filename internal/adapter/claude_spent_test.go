package adapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

// failedClaude runs claude's ParseOutcome on a failure whose error text is the given
// stderr text (no JSON stdout, exit 1).
func failedClaude(t *testing.T, stderrText string) Outcome {
	t.Helper()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(stderrText), 0o644); err != nil {
		t.Fatal(err)
	}
	return (claude{}).ParseOutcome(1, "not json\n", dir, stderr)
}

// TestClaudeSpentPatterns is milestone 6a: a failed outcome carrying each listed string
// sets Spent to the right value, case-insensitively, and is never transient.
func TestClaudeSpentPatterns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"Error: you hit your limit for this month", types.SpentQuota},
		{"You've hit your usage limit", types.SpentQuota},
		{"out of extra usage", types.SpentQuota},
		{"usage limit reached", types.SpentQuota},
		{"credit balance is too low", types.SpentQuota},
		{"requires usage credits to continue", types.SpentQuota},
		{"exceeds your group's budget", types.SpentQuota},
		{"rate_limit_error", types.SpentRate},
		{"temporarily limiting requests", types.SpentRate},
		{"HIT YOUR LIMIT", types.SpentQuota}, // case-insensitive
		{"stream disconnected", ""},
	} {
		oc := failedClaude(t, tc.text)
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
			t.Errorf("%q: claude names no reset time, ResetAt %v", tc.text, oc.ResetAt)
		}
	}
	// a 429 status shows in the error text as api_error_status 429
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	oc := (claude{}).ParseOutcome(1, `{"subtype":"error","is_error":true,"api_error_status":429}`, dir, stderr)
	if oc.Spent != types.SpentRate {
		t.Errorf("api_error_status 429: spent %q, want %q", oc.Spent, types.SpentRate)
	}
	// a 503 is transient, but a spent account wins: never transient
	oc = (claude{}).ParseOutcome(1, `{"subtype":"error","is_error":true,"api_error_status":503}`, dir, stderr)
	if !oc.Transient || oc.Spent != "" {
		t.Errorf("503 alone: transient %v spent %q", oc.Transient, oc.Spent)
	}
	if err := os.WriteFile(stderr, []byte("temporarily limiting requests\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oc = (claude{}).ParseOutcome(1, `{"subtype":"error","is_error":true,"api_error_status":503}`, dir, stderr)
	if oc.Spent != types.SpentRate || oc.Transient {
		t.Errorf("503 + rate-limit text: spent %q transient %v, want rate and not transient", oc.Spent, oc.Transient)
	}
}

// TestClaudeSpentOnlyFromFailureText is milestone 6a: a successful outcome whose report
// mentions "rate limit" and "usage limit reached" sets nothing — the words are matched
// only in the failure text, never in the report.
func TestClaudeSpentOnlyFromFailureText(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout := `{"subtype":"success","result":"Reviewing the rate limit handling: the usage limit reached branch looks right.\nSTATUS: done"}`
	oc := (claude{}).ParseOutcome(0, stdout, dir, stderr)
	if oc.Status != types.StatusDone {
		t.Errorf("status %q, want done", oc.Status)
	}
	if oc.Spent != "" || oc.ResetAt != 0 || oc.Error != "" {
		t.Errorf("successful outcome sets spent state: spent %q resetAt %v error %q", oc.Spent, oc.ResetAt, oc.Error)
	}
}
