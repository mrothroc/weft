//go:build unix

package cliexec_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexec "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

func feedbackWireQuest(t *testing.T) *iexecutor.Quest {
	t.Helper()
	var quest iexecutor.Quest
	if err := json.Unmarshal([]byte(`{"task":{"id":"fixture","description":"original task"},"revision":{"attempt":1,"gate_name":"inspect","findings":[{"severity":"MEDIUM","message":"repair the original boundary"}]},"resume_decisions":[{"question":"Which boundary?","answer":"Use the existing port"}]}`), &quest); err != nil {
		t.Fatal(err)
	}
	return &quest
}

func TestBuiltinFeedbackPromptSeams(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, surface := range []builtins.Surface{builtins.SurfaceInProcess, builtins.SurfaceWorker} {
		for _, name := range []string{"claude", "codex", "opencode", "pi"} {
			label := "inprocess/"
			if surface == builtins.SurfaceWorker {
				label = "worker/"
			}
			t.Run(label+name, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				root := t.TempDir()
				capture := filepath.Join(root, "capture")
				t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
				binary := filepath.Join(root, name)
				script := "#!/bin/sh\nFEEDBACK_CAPTURE='" + strings.ReplaceAll(capture, "'", "'\\''") + "'\nprintf '%s\\000' \"$@\" > \"$FEEDBACK_CAPTURE.argv\"\ncat > \"$FEEDBACK_CAPTURE.stdin\"\nprintf 'fixture completed\\n'\n"
				if name == "codex" {
					executortest.WriteFakeEngine(t, binary, script)
				} else {
					executortest.WriteFakeExecutable(t, binary, script)
				}
				registry := iexecutor.NewExecutorRegistry()
				builtins.Register(registry, builtins.Options{Surface: surface, Verbosity: coreexec.VerbosityQuiet, LookPath: func(string) (string, error) { return binary, nil }})
				if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: name, Adapter: name, MaxConcurrent: 1}}); err != nil {
					t.Fatal(err)
				}
				adapter, err := registry.Create(name, "")
				if err != nil {
					t.Fatal(err)
				}
				events, err := adapter.Execute(t.Context(), root, feedbackWireQuest(t))
				if err != nil {
					t.Fatal(err)
				}
				for range events {
				} // Prompt delivery, not engine-specific stdout grammar, is under test.
				argv, err := os.ReadFile(capture + ".argv")
				if err != nil {
					t.Fatal(err)
				}
				stdin, err := os.ReadFile(capture + ".stdin")
				if err != nil {
					t.Fatal(err)
				}
				got := string(argv) + "\n" + string(stdin)
				for _, want := range []string{"MEDIUM", "repair the original boundary", "Which boundary?", "Use the existing port", "review DATA"} {
					if !strings.Contains(got, want) {
						t.Errorf("%s child input dropped %q: argv=%q stdin=%q", label+name, want, argv, stdin)
					}
				}
			})
		}
	}
}

func TestStdioFeedbackWire(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	capture := filepath.Join(root, "request")
	t.Setenv("FEEDBACK_CAPTURE", capture)
	binary := filepath.Join(root, "stdio-recorder")
	script := "#!/bin/sh\nFEEDBACK_CAPTURE='" + strings.ReplaceAll(capture, "'", "'\\''") + "'\ncat > \"$FEEDBACK_CAPTURE\"\nprintf '%s\\n' '{\"action\":\"complete\",\"task_id\":\"fixture\"}'\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	events, err := stdio.NewStdioExecutor(binary).Execute(t.Context(), root, feedbackWireQuest(t))
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var request iexecutor.ExecuteRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatalf("stdio transport changed shape: %v", err)
	}
	for _, want := range []string{"MEDIUM", "repair the original boundary", "Which boundary?", "Use the existing port", "review DATA"} {
		if !strings.Contains(string(request.Quest), want) {
			t.Errorf("stdio Quest dropped %q: %s", want, request.Quest)
		}
	}
}
