// Package guide holds the lead's guide: the instructions baton gives the agent CLI that
// leads a session, embedded from guide.md.
package guide

import (
	_ "embed"
)

//go:embed guide.md
var guideMD string

//go:embed setup.md
var setupMD string

// Setup is the setup guide: how the lead sets baton up, adds workers, changes the lead and
// points a CLI at a local model, with two example setups. `baton guide setup` prints it.
func Setup() string { return setupMD }

// Text is the guide with a final section naming the session's workers: the given
// `baton workers` table in a code block, then, when self is set (baton started the
// lead), which worker the lead itself is.
func Text(workers, self string) string {
	text := guideMD + "\n## Your workers right now\n\n```\n" + workers + "```\n"
	if self != "" {
		text += "\nYou are " + self + ".\n"
	}
	return text
}
