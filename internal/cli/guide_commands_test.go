package cli

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/guide"
)

// TestGuideCommandsExist: every `baton CMD` the guides tell a lead to run names a real
// command, and every --flag on such a line appears in the usage text, so the guides
// can't promise a command or flag that doesn't exist.
func TestGuideCommandsExist(t *testing.T) {
	known := map[string]bool{}
	for _, c := range []string{"lead", "guide", "setup", "explore", "challenge", "write", "review",
		"show", "diff", "apply", "clean", "list", "watch", "usage", "workers", "doctor"} {
		known[c] = true
	}
	// A command is `baton X` in inline code, or a code-block line starting with baton.
	inlineRE := regexp.MustCompile("`baton ([a-z-]+)([^`\n]*)")
	blockRE := regexp.MustCompile(`^baton ([a-z-]+)(.*)`)
	flagRE := regexp.MustCompile(`--[a-z][a-z-]*`)
	for name, text := range map[string]string{"guide.md": guide.Text("", ""), "setup.md": guide.Setup()} {
		var found [][]string
		inBlock := false
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "```") {
				inBlock = !inBlock
				continue
			}
			if inBlock {
				if m := blockRE.FindStringSubmatch(line); m != nil {
					found = append(found, m)
				}
				continue
			}
			found = append(found, inlineRE.FindAllStringSubmatch(line, -1)...)
		}
		for _, m := range found {
			cmd := m[1]
			if strings.HasPrefix(cmd, "-") {
				continue // `baton --as W`, a global flag: checked below
			}
			if !known[cmd] {
				t.Errorf("%s: `baton %s` is not a command", name, cmd)
			}
			for _, f := range flagRE.FindAllString(m[0], -1) {
				if !strings.Contains(usage, f) {
					t.Errorf("%s: %q on `baton %s%s` is not in the usage", name, f, cmd, m[2])
				}
			}
		}
	}
}
