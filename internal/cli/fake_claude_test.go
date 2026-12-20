package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

func init() { fakeCLIs["claude"] = func() int { return fakeClaude(os.Args[1:]) } }

// fakeClaude plays the claude CLI: it reads the prompt from stdin, prints the
// --output-format json result object and exits 0. BATON_FAKE_LOG logs the argv and the
// prompt; BATON_FAKE_CLAUDE_API_ERROR makes the result an is_error one with that
// api_error_status; BATON_FAKE_CLAUDE_EXIT sets the exit code (with stderr lines);
// BATON_FAKE_VERDICT makes the report a review report ending in a VERDICT line (and no
// STATUS line).
func fakeClaude(args []string) int {
	prompt, _ := io.ReadAll(os.Stdin)
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
	}
	result := map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "api_error_status": nil,
		"num_turns":   4,
		"result":      "fake claude report: investigated the code\nSTATUS: done",
		"stop_reason": "end_turn", "terminal_reason": "completed",
		"total_cost_usd": 0.00069,
		"usage": map[string]any{
			"input_tokens": 2, "cache_creation_input_tokens": 0,
			"cache_read_input_tokens": 11787, "output_tokens": 10,
		},
	}
	if s := os.Getenv("BATON_FAKE_CLAUDE_API_ERROR"); s != "" {
		n, _ := strconv.Atoi(s)
		result["is_error"] = true
		result["subtype"] = "error_api"
		result["api_error_status"] = n
		result["result"] = ""
	}
	if v := os.Getenv("BATON_FAKE_VERDICT"); v != "" {
		result["result"] = "fake claude review: read the diff and the code around it\nVERDICT: " + v
	}
	data, _ := json.Marshal(result)
	fmt.Println(string(data))
	code := 0
	if s := os.Getenv("BATON_FAKE_CLAUDE_EXIT"); s != "" {
		code, _ = strconv.Atoi(s)
	}
	if code != 0 {
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(os.Stderr, "fake claude error line %d\n", i)
		}
	}
	return code
}
