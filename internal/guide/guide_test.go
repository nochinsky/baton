package guide

import (
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	workers := "mistral         vibe     -                        cheap    3 -\n" +
		"claude          claude   sonnet                   scarce   1 -\n"
	text := Text(workers)
	// the guide itself, unchanged from guide.md
	if !strings.HasPrefix(text, "# baton: you are the lead\n") {
		t.Errorf("text does not start with the guide:\n%.200s", text)
	}
	if !strings.Contains(text, "## Writing a task") {
		t.Errorf("text lacks the guide's sections:\n%.200s", text)
	}
	// then the workers section: the table in a code block, as the last thing
	want := "\n## Your workers right now\n\n```\n" + workers + "```\n"
	if !strings.HasSuffix(text, want) {
		t.Errorf("text does not end with the workers section:\n...%s", text[len(text)-len(want)-50:])
	}
	if strings.Count(text, "## Your workers right now") != 1 {
		t.Errorf("workers section appears more than once")
	}
}
