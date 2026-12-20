package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func init() { fakeCLIs["opencode"] = func() int { return fakeOpencode(os.Args[1:]) } }

// fakeOpencode plays the opencode CLI (opencode run --standalone --format json --auto ...):
// it reads the prompt from stdin, prints the JSON event lines of a successful run — a
// step with a tool call, then a step whose text answer ends in a STATUS line, each step
// finished with its reason, cost and tokens — and exits 0. BATON_FAKE_LOG logs the argv
// and the prompt.
func fakeOpencode(args []string) int {
	prompt, _ := io.ReadAll(os.Stdin)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
	}
	for _, line := range []string{
		`{"type":"step_start","part":{"messageID":"msg_A","type":"step-start"}}`,
		`{"type":"tool_use","part":{"messageID":"msg_A","type":"tool","tool":"bash","state":{"status":"completed"}}}`,
		`{"type":"step_finish","part":{"messageID":"msg_A","type":"step-finish","reason":"tool-calls","cost":0.25,"tokens":{"input":9818,"output":32,"reasoning":0,"cache":{"read":100,"write":0}}}}`,
		`{"type":"step_start","part":{"messageID":"msg_B","type":"step-start"}}`,
		`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"fake opencode report: investigated the code\nSTATUS: done"}}`,
		`{"type":"step_finish","part":{"messageID":"msg_B","type":"step-finish","reason":"stop","cost":0.5,"tokens":{"input":500,"output":10,"reasoning":5,"cache":{"read":50,"write":0}}}}`,
	} {
		fmt.Println(line)
	}
	return 0
}
