package main

import (
	"bufio"
	"encoding/json"
	"io"
	"reflect"
	"strings"
)

// inspectEvents requires an actual bash tool call and its matching result. It
// never treats an assistant's claim of success as execution evidence, and never
// forwards native event text to logs or the baseline record.
func inspectEvents(r io.Reader, command string, want helperResult) (session, witness bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 2*1024*1024)
	calls := map[string]bool{}
	for scanner.Scan() {
		var e struct {
			Type       string `json:"type"`
			ToolCallID string `json:"toolCallId"`
			ToolName   string `json:"toolName"`
			IsError    bool   `json:"isError"`
			Args       struct {
				Command string `json:"command"`
			} `json:"args"`
			Result struct {
				Content []struct{ Type, Text string } `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			return false, false
		}
		if e.Type == "session" {
			session = true
		}
		if e.Type == "tool_execution_start" && e.ToolName == "bash" && e.Args.Command == command {
			calls[e.ToolCallID] = true
		}
		if e.Type == "tool_execution_end" && calls[e.ToolCallID] && !e.IsError {
			for _, part := range e.Result.Content {
				if part.Type != "text" {
					continue
				}
				// Bash can append timing/exit metadata after stdout; match one full JSON line.
				for _, line := range strings.Split(part.Text, "\n") {
					// A fresh value per line: Unmarshal keeps fields a line omits.
					var got helperResult
					if json.Unmarshal([]byte(line), &got) == nil && reflect.DeepEqual(got, want) {
						witness = true
					}
				}
			}
		}
	}
	if scanner.Err() != nil {
		return false, false
	}
	return session, witness
}
