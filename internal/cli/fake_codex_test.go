package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func init() { fakeCLIs["codex"] = func() int { return fakeCodex(os.Args[1:]) } }

// fakeCodex plays the codex CLI (codex exec --json ... -): it reads the prompt from
// stdin, prints the JSON event lines of a successful run — a thread.started, an
// agent_message item ending in a STATUS line, and a turn.completed with usage — and
// exits 0. BATON_FAKE_LOG logs the argv and the prompt.
func fakeCodex(args []string) int {
	prompt, _ := io.ReadAll(os.Stdin)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
	}
	for _, line := range []string{
		`{"type":"thread.started","thread_id":"thread-1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"fake codex report: investigated the code\nSTATUS: done"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":12065,"cached_input_tokens":7988,"cache_write_input_tokens":0,"output_tokens":1626,"reasoning_output_tokens":0}}`,
	} {
		fmt.Println(line)
	}
	return 0
}
