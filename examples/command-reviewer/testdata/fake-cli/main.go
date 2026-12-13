// Command fake-cli is a hermetic stand-in for an operator's CLI reviewer. It
// reads a V1 request on stdin and, depending on COMMAND_REVIEWER_MODE, emits a
// V1 response, misbehaves, or records an invocation count. Tests build it with
// `go build`; it is never shipped and never touches the network.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func main() {
	if path := os.Getenv("COMMAND_REVIEWER_COUNT"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(f, "1")
			_ = f.Close()
		}
	}
	raw, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	switch os.Getenv("COMMAND_REVIEWER_MODE") {
	case "crash":
		os.Exit(3)
	case "hang":
		time.Sleep(60 * time.Second)
	case "malformed":
		fmt.Print("{not json")
	case "oversized":
		fmt.Print(strings.Repeat("x", 2<<20))
	case "empty":
	case "wrong-input":
		writeResponse(raw, strings.Repeat("0", 64))
	case "nonzero":
		writeResponse(raw, requestInputID(raw))
		os.Exit(1)
	default:
		writeResponse(raw, requestInputID(raw))
	}
}

func writeResponse(request []byte, inputID string) {
	var parsed struct {
		Reviewer struct {
			ReviewerID string `json:"reviewer_id"`
			Model      string `json:"model"`
		} `json:"reviewer"`
	}
	_ = json.Unmarshal(request, &parsed)
	reviewerID := parsed.Reviewer.ReviewerID
	if reviewerID == "" {
		reviewerID = "fake-reviewer"
	}
	model := parsed.Reviewer.Model
	if model == "" {
		model = "fake-model"
	}
	out, _ := json.Marshal(map[string]any{
		"version":     1,
		"input_id":    inputID,
		"disposition": "APPROVED",
		"findings":    []any{},
		"summary":     "fake approval",
		"reviewer_id": reviewerID,
		"trust_kind":  "external",
		"model":       model,
	})
	fmt.Print(string(out))
}

func requestInputID(request []byte) string {
	var parsed struct {
		InputID string `json:"input_id"`
	}
	_ = json.Unmarshal(request, &parsed)
	return parsed.InputID
}
