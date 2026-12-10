//go:build unix

package cliexec_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexec "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// Captures actual child input on both legacy worker transports. Existing JSON
// delivery of revision is preserved; all transports also need readable framing.
func TestCLIWorkerFeedbackTransport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, stdin := range []bool{false, true} {
		name := "argv"
		if stdin {
			name = "stdin"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			root := t.TempDir()
			binary := filepath.Join(root, "recorder")
			script := "#!/bin/sh\nif [ \"$#\" -gt 0 ]; then printf '%s' \"$1\" > \"${0%/*}/capture\"; else cat > \"${0%/*}/capture\"; fi\nprintf 'complete'\n"
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			var quest iexecutor.Quest
			if err := json.Unmarshal([]byte(`{"task":{"id":"fixture","description":"preserve this"},"revision":{"attempt":1,"gate_name":"inspect","findings":[{"severity":"HIGH","message":"repair boundary"}]},"resume_decisions":[{"question":"Which boundary?","answer":"Existing port"}]}`), &quest); err != nil {
				t.Fatal(err)
			}
			adapter := &cliexec.CLIExecutor{Binary: binary, Stdin: stdin, Verbosity: coreexec.VerbosityQuiet}
			events, err := adapter.Execute(context.Background(), root, &quest)
			if err != nil {
				t.Fatal(err)
			}
			completed := false
			for event := range events {
				if _, ok := event.(iexecutor.CompleteEvent); ok {
					completed = true
				}
			}
			if !completed {
				t.Fatal("recorder did not complete")
			}
			raw, err := os.ReadFile(filepath.Join(root, "capture"))
			if err != nil {
				t.Fatal(err)
			}
			got := string(raw)
			for _, want := range []string{"preserve this", "HIGH", "repair boundary", "Which boundary?", "Existing port", "review DATA"} {
				if !strings.Contains(got, want) {
					t.Errorf("%s transport dropped %q: %s", name, want, got)
				}
			}
			if stdin && !json.Valid(raw) {
				t.Errorf("legacy JSON transport changed shape: %s", raw)
			}
		})
	}
}
