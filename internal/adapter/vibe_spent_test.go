package adapter

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// failedVibe runs vibe's ParseOutcome on a failure whose error text is the given
// stderr text (empty stdout, exit 1).
func failedVibe(t *testing.T, stderrText string) Outcome {
	t.Helper()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(stderrText), 0o644); err != nil {
		t.Fatal(err)
	}
	return (vibe{}).ParseOutcome(1, "", dir, stderr)
}

// TestVibeSpentPatterns is milestone 6a: a failed outcome carrying each listed string
// sets Spent to the right value, and is never transient.
func TestVibeSpentPatterns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"Error: out of vibe allowance for this month", types.SpentQuota},
		{"usage_limit", types.SpentQuota},
		{"billing_denied", types.SpentQuota},
		{"no credit left", types.SpentQuota},
		{"rate limit exceeded", types.SpentRate},
		{"rate_limited", types.SpentRate},
		{"OUT OF VIBE ALLOWANCE", types.SpentQuota}, // case-insensitive
		{"stream disconnected", ""},
	} {
		oc := failedVibe(t, tc.text)
		if oc.Status != types.StatusFailed {
			t.Errorf("%q: status %q, want failed", tc.text, oc.Status)
		}
		if oc.Spent != tc.want {
			t.Errorf("%q: spent %q, want %q", tc.text, oc.Spent, tc.want)
		}
		if oc.Spent != "" && oc.Transient {
			t.Errorf("%q: a spent outcome is never transient", tc.text)
		}
	}
	// the keyring timeout is transient, but a spent account wins: never transient
	oc := failedVibe(t, "The OS keyring has not answered for OIDC credentials\nrate limit exceeded\n")
	if oc.Spent != types.SpentRate || oc.Transient {
		t.Errorf("keyring + rate limit: spent %q transient %v, want rate and not transient", oc.Spent, oc.Transient)
	}
}

// TestVibeSpentOnlyFromFailureText is milestone 6a: a successful outcome whose report
// mentions "rate limit" and "usage limit reached" sets nothing — the report is stdout,
// and only the failure text is matched.
func TestVibeSpentOnlyFromFailureText(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout := "Reviewing the rate limit handling: the usage limit reached branch looks right.\nSTATUS: done\n"
	oc := (vibe{}).ParseOutcome(0, stdout, dir, stderr)
	if oc.Status != types.StatusDone {
		t.Errorf("status %q, want done", oc.Status)
	}
	if oc.Spent != "" || oc.ResetAt != 0 || oc.Error != "" {
		t.Errorf("successful outcome sets spent state: spent %q resetAt %v error %q", oc.Spent, oc.ResetAt, oc.Error)
	}
}

// TestVibeResetAt is milestone 6a: "It resets on January 2, 2006." in the failure text
// becomes ResetAt, local midnight of that date; without the sentence it stays 0.
func TestVibeResetAt(t *testing.T) {
	oc := failedVibe(t, "out of vibe allowance\nIt resets on January 2, 2006.\n")
	if oc.Spent != types.SpentQuota {
		t.Fatalf("spent %q, want quota", oc.Spent)
	}
	want := float64(time.Date(2006, 1, 2, 0, 0, 0, 0, time.Local).Unix())
	if oc.ResetAt != want {
		t.Errorf("ResetAt %v, want local midnight %v", oc.ResetAt, want)
	}
	// no reset sentence: 0
	oc = failedVibe(t, "out of vibe allowance\n")
	if oc.ResetAt != 0 {
		t.Errorf("no reset sentence: ResetAt %v", oc.ResetAt)
	}
	// a reset sentence on a failure that names no spent account records nothing
	oc = failedVibe(t, "stream disconnected\nIt resets on January 2, 2006.\n")
	if oc.Spent != "" || oc.ResetAt != 0 {
		t.Errorf("non-spent failure: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
}
