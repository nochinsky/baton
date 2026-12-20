package adapter

import "testing"

// TestBudgets is robustness C2 item 6: each adapter reports which of --max-turns /
// --max-tokens its CLI honours — vibe both, claude turns only, codex, opencode and agy
// neither.
func TestBudgets(t *testing.T) {
	for _, c := range []struct {
		cli           string
		turns, tokens bool
	}{
		{"vibe", true, true},
		{"claude", true, false},
		{"codex", false, false},
		{"opencode", false, false},
		{"agy", false, false},
	} {
		a, err := For(c.cli)
		if err != nil {
			t.Fatalf("For(%q): %v", c.cli, err)
		}
		turns, tokens := a.Budgets()
		if turns != c.turns || tokens != c.tokens {
			t.Errorf("%s.Budgets() = (%v, %v), want (%v, %v)", c.cli, turns, tokens, c.turns, c.tokens)
		}
	}
}
