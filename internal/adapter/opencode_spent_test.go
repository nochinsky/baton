package adapter

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// failedOpencode runs opencode's ParseOutcome on a failure whose error text is the
// given stderr text (no events, exit 1).
func failedOpencode(t *testing.T, stderrText string) Outcome {
	t.Helper()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(stderrText), 0o644); err != nil {
		t.Fatal(err)
	}
	return (opencode{}).ParseOutcome(1, "", dir, stderr)
}

// TestOpencodeSpentPatterns is milestone 6a: a failed outcome carrying each listed
// string sets Spent to the right value, and is never transient.
func TestOpencodeSpentPatterns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"usage limit reached", types.SpentQuota},
		{"quota-exceeded", types.SpentQuota},
		{"provider.quota", types.SpentQuota},
		{"allowance in third-party apps", types.SpentQuota},
		{"rate limit exceeded", types.SpentRate},
		{"too many requests", types.SpentRate},
		{"provider.rate-limit", types.SpentRate},
		{"TOO MANY REQUESTS", types.SpentRate}, // case-insensitive
		{"stream disconnected", ""},
	} {
		oc := failedOpencode(t, tc.text)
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
	// an overloaded server is transient, but a spent account wins: never transient
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	out := "{\"type\":\"error\",\"error\":{\"message\":\"HTTP 503: too many requests\"}}\n"
	oc := (opencode{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != types.SpentRate || oc.Transient {
		t.Errorf("503 + too many requests: spent %q transient %v, want rate and not transient", oc.Spent, oc.Transient)
	}
}

// TestOpencodeSpentOnlyFromFailureText is milestone 6a: a successful outcome whose
// report mentions "rate limit" and "usage limit reached" sets nothing.
func TestOpencodeSpentOnlyFromFailureText(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	out := "{\"type\":\"text\",\"part\":{\"id\":\"p1\",\"messageID\":\"m1\",\"text\":\"Reviewing rate limit handling; the usage limit reached branch looks right.\\nSTATUS: done\"}}\n" +
		"{\"type\":\"step_finish\",\"part\":{\"id\":\"p2\",\"messageID\":\"m1\",\"reason\":\"end_turn\"}}\n"
	oc := (opencode{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone {
		t.Errorf("status %q, want done", oc.Status)
	}
	if oc.Spent != "" || oc.ResetAt != 0 || oc.Error != "" {
		t.Errorf("successful outcome sets spent state: spent %q resetAt %v error %q", oc.Spent, oc.ResetAt, oc.Error)
	}
}

// TestOpencodeResetAt is milestone 6a: "It resets in 2h 5m." / "3d 4h" in the failure
// text becomes ResetAt, relative to now; without the sentence it stays 0.
func TestOpencodeResetAt(t *testing.T) {
	oc := failedOpencode(t, "rate limit exceeded\nIt resets in 2h 5m.\n")
	if oc.Spent != types.SpentRate {
		t.Fatalf("spent %q, want rate", oc.Spent)
	}
	want := float64(time.Now().Add(2*time.Hour + 5*time.Minute).Unix())
	if math.Abs(oc.ResetAt-want) > 5 {
		t.Errorf("ResetAt %v, want about %v (now + 2h5m)", oc.ResetAt, want)
	}
	// days and hours
	oc = failedOpencode(t, "usage limit reached\nIt resets in 3d 4h.\n")
	want = float64(time.Now().Add(3*24*time.Hour + 4*time.Hour).Unix())
	if math.Abs(oc.ResetAt-want) > 5 {
		t.Errorf("ResetAt %v, want about %v (now + 3d4h)", oc.ResetAt, want)
	}
	// minutes alone
	oc = failedOpencode(t, "rate limit exceeded\nIt resets in 45m.\n")
	want = float64(time.Now().Add(45 * time.Minute).Unix())
	if math.Abs(oc.ResetAt-want) > 5 {
		t.Errorf("ResetAt %v, want about %v (now + 45m)", oc.ResetAt, want)
	}
	// no reset sentence: 0
	oc = failedOpencode(t, "rate limit exceeded\n")
	if oc.ResetAt != 0 {
		t.Errorf("no reset sentence: ResetAt %v", oc.ResetAt)
	}
	// a reset sentence on a failure that names no spent account records nothing
	oc = failedOpencode(t, "stream disconnected\nIt resets in 2h 5m.\n")
	if oc.Spent != "" || oc.ResetAt != 0 {
		t.Errorf("non-spent failure: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
}
