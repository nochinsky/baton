package adapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nochinsky/baton/internal/types"
)

// failedCodex runs codex's ParseOutcome on a failure whose error text is the given
// stderr text (no events, exit 1).
func failedCodex(t *testing.T, stderrText string) Outcome {
	t.Helper()
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(stderrText), 0o644); err != nil {
		t.Fatal(err)
	}
	return (codex{}).ParseOutcome(1, "", dir, stderr)
}

// TestCodexSpentPatterns is milestone 6a: a failed outcome carrying each listed string
// sets Spent to the right value, and is never transient.
func TestCodexSpentPatterns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"You’ve hit your usage limit", types.SpentQuota}, // curly apostrophe U+2019
		{"usage_limit_reached", types.SpentQuota},
		{"quota_exceeded", types.SpentQuota},
		{"api_spend_limit_exceeded", types.SpentQuota},
		{"purchase more credits to continue", types.SpentQuota},
		{"credits_depleted", types.SpentQuota},
		{"upgrade to plus to continue", types.SpentQuota},
		{"rate_limit_reached", types.SpentRate},
		{"rate limit exceeded", types.SpentRate},
		{"RATE LIMIT reached", types.SpentRate}, // case-insensitive
		{"stream disconnected", ""},
	} {
		oc := failedCodex(t, tc.text)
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
	out := codexLines(`{"type":"turn.failed","error":{"message":"HTTP 503: rate limit reached"}}`)
	oc := (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != types.SpentRate || oc.Transient {
		t.Errorf("503 + rate limit: spent %q transient %v, want rate and not transient", oc.Spent, oc.Transient)
	}
}

// TestCodexSpentOnlyFromFailureText is milestone 6a: a successful outcome whose report
// mentions "rate limit" and "usage limit reached" sets nothing.
func TestCodexSpentOnlyFromFailureText(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	out := codexLines(
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"Reviewing rate limit handling; the usage limit reached branch looks right.\nSTATUS: done"}}`,
		codexUsageLine,
	)
	oc := (codex{}).ParseOutcome(0, out, dir, stderr)
	if oc.Status != types.StatusDone {
		t.Errorf("status %q, want done", oc.Status)
	}
	if oc.Spent != "" || oc.ResetAt != 0 || oc.Error != "" {
		t.Errorf("successful outcome sets spent state: spent %q resetAt %v error %q", oc.Spent, oc.ResetAt, oc.Error)
	}
}

// TestCodexResetAt is milestone 6a: a resets_at number in the failure JSON becomes
// ResetAt, at the top level or in the error object; without a spent outcome it is not
// recorded.
func TestCodexResetAt(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "stderr.log")
	if err := os.WriteFile(stderr, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	// in the error object of a turn.failed event
	out := codexLines(`{"type":"turn.failed","error":{"message":"You’ve hit your usage limit","resets_at":1893456000}}`)
	oc := (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != types.SpentQuota || oc.ResetAt != 1893456000 {
		t.Errorf("error.resets_at: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
	// at the top level of an error event
	out = codexLines(`{"type":"error","message":"quota_exceeded","resets_at":1893456001}`)
	oc = (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != types.SpentQuota || oc.ResetAt != 1893456001 {
		t.Errorf("top-level resets_at: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
	// no resets_at: ResetAt stays 0
	out = codexLines(`{"type":"turn.failed","error":{"message":"quota_exceeded"}}`)
	oc = (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != types.SpentQuota || oc.ResetAt != 0 {
		t.Errorf("no resets_at: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
	// a resets_at on a failure that names no spent account records nothing
	out = codexLines(`{"type":"turn.failed","error":{"message":"stream disconnected","resets_at":1893456000}}`)
	oc = (codex{}).ParseOutcome(1, out, dir, stderr)
	if oc.Spent != "" || oc.ResetAt != 0 {
		t.Errorf("non-spent failure: spent %q resetAt %v", oc.Spent, oc.ResetAt)
	}
}
