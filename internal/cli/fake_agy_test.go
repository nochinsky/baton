package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func init() { fakeCLIs["agy"] = func() int { return fakeAgy(os.Args[1:]) } }

// agyPointerPrefix and agyPointerSuffix are the -p= pointer the agy adapter passes: the
// prompt file's path sits between them.
const (
	agyPointerPrefix = "-p=Your task is in the file "
	agyPointerSuffix = ". Read it first and follow it exactly."
)

// fakeAgy plays the agy CLI (agy --output-format json ... -p=POINTER): it reads the
// prompt file the -p= pointer names, failing like agy does when the pointer is missing
// or the file unreadable, prints the single JSON object of a successful run — a response
// ending in a STATUS line, with usage, no finished_reason — and exits 0. BATON_FAKE_LOG
// logs the argv and the prompt it read.
func fakeAgy(args []string) int {
	fail := func(msg string) int {
		out, _ := json.Marshal(map[string]any{
			"conversation_id": "", "status": "ERROR", "response": "",
			"error": msg, "finished_reason": "error",
		})
		fmt.Println(string(out))
		return 1
	}
	var promptFile string
	for _, a := range args {
		if strings.HasPrefix(a, agyPointerPrefix) && strings.HasSuffix(a, agyPointerSuffix) {
			promptFile = strings.TrimSuffix(strings.TrimPrefix(a, agyPointerPrefix), agyPointerSuffix)
		}
	}
	if promptFile == "" {
		return fail("no -p= pointer in the argv")
	}
	prompt, err := os.ReadFile(promptFile)
	if err != nil {
		return fail("cannot read the prompt file: " + err.Error())
	}
	if log := os.Getenv("BATON_FAKE_LOG"); log != "" {
		data, _ := json.Marshal(args)
		os.WriteFile(filepath.Join(log, "argv.json"), data, 0o644)
		os.WriteFile(filepath.Join(log, "prompt.md"), prompt, 0o644)
	}
	out, _ := json.Marshal(map[string]any{
		"conversation_id":  "conv-1",
		"status":           "SUCCESS",
		"response":         "fake agy report: investigated the code\nSTATUS: done",
		"duration_seconds": 2.1,
		"num_turns":        1,
		"usage": map[string]any{
			"input_tokens":      12070,
			"output_tokens":     36,
			"thinking_tokens":   29,
			"cache_read_tokens": 4,
			"total_tokens":      12106,
		},
	})
	fmt.Println(string(out))
	return 0
}
