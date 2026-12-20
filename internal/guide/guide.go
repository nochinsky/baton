// Package guide holds the lead's guide: the instructions baton gives the agent CLI that
// leads a session, embedded from guide.md.
package guide

import (
	_ "embed"
)

//go:embed guide.md
var guideMD string

// Text is the guide with a final section naming the session's workers: the given
// `baton workers` table in a code block.
func Text(workers string) string {
	return guideMD + "\n## Your workers right now\n\n```\n" + workers + "```\n"
}
