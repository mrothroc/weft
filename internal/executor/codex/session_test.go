package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func sessionFake(t *testing.T, output string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake")
	record := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + record + "'\npwd > '" + record + ".cwd'\ncat > '" + record + ".stdin'\ncat <<'EVENTS'\n" + output + "\nEVENTS\n"
	executortest.WriteFakeEngine(t, path, script)
	return path, record
}
func sessionConfig() executor.ExecutorConfig {
	return executor.ExecutorConfig{Name: "engine-a", Model: "model-a", Options: map[string]string{"effort": "high"}, Invocation: &executor.InvocationSettings{Session: &executor.NativeSessionRequest{Principal: "author", PortabilityScope: "scope"}}}
}
func TestCodexExecutionArgvFreshAndResume(t *testing.T) {
	for _, worker := range []bool{false, true} {
		name := "inprocess"
		if worker {
			name = "worker"
		}
		t.Run(name, func(t *testing.T) {
			for _, resume := range []bool{false, true} {
				t.Run(map[bool]string{false: "fresh", true: "resume"}[resume], func(t *testing.T) {
					binary, record := sessionFake(t, "{\"type\":\"thread.started\",\"thread_id\":\"native-a\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\"}")
					cfg := sessionConfig()
					workspace := t.TempDir()
					if resume {
						cfg.Model = "model-b"
						cfg.Options["effort"] = "medium"
						cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{Engine: "engine-a", SessionID: "native-a", AdapterVersion: "codex-json-v1", Principal: "author", PortabilityScope: "scope"}
					}
					factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
					if worker {
						factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
					}
					adapter, err := factory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					events, err := adapter.Execute(t.Context(), workspace, testQuest())
					if err != nil {
						t.Fatal(err)
					}
					var seen []executor.Event
					for event := range events {
						if _, progress := event.(executor.ProgressEvent); !progress {
							seen = append(seen, event)
						}
					}
					if len(seen) != 2 {
						t.Fatalf("observation and completion required: %#v", seen)
					}
					observation, ok := seen[0].(executor.NativeSessionEvent)
					if !ok || observation.Session.SessionID != "native-a" || observation.Session.Principal != "author" || observation.Session.SettingsDigest == "" {
						t.Fatalf("missing structured session: %#v", seen)
					}
					complete, ok := seen[1].(executor.CompleteEvent)
					if !ok || len(complete.Evidence) == 0 || complete.Evidence[0].Content != "answer" {
						t.Fatalf("canonical completion: %#v", seen)
					}
					data, err := os.ReadFile(record)
					if err != nil {
						t.Fatal(err)
					}
					got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
					want := []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a"}
					if !worker {
						want = append(want, "-C", workspace)
					}
					want = append(want, "-c", `model_reasoning_effort="high"`, "--json", "-")
					if resume {
						want = []string{"exec", "resume", "native-a", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "--json", "-"}
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("argv=%q want=%q", got, want)
					}
					cwd, err := os.ReadFile(record + ".cwd")
					if err != nil || strings.TrimSpace(string(cwd)) != workspace {
						t.Fatal("cwd", string(cwd), err)
					}
					stdin, err := os.ReadFile(record + ".stdin")
					if err != nil || len(stdin) == 0 {
						t.Fatal("prompt transport", err)
					}
				})
			}
		})
	}
}
func TestCodexNativeFailureDoesNotComplete(t *testing.T) {
	for _, output := range []string{`{"type":"turn.completed"}`, "{broken", `{"type":"thread.started","thread_id":"a"}` + "\n" + `{"type":"thread.started","thread_id":"b"}`, `{"type":"thread.started","thread_id":"native-a"}` + "\n" + `{"type":"turn.failed","error":{"message":"denied"}}`, `{"type":"thread.started","thread_id":"native-a","model":"wrong"}`} {
		t.Run(output, func(t *testing.T) {
			binary, _ := sessionFake(t, output)
			factory := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
			adapter, err := factory(sessionConfig())
			if err != nil {
				t.Fatal(err)
			}
			ch, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			failed := false
			for ev := range ch {
				if _, ok := ev.(executor.CompleteEvent); ok {
					t.Fatal("invalid native output completed")
				}
				if _, ok := ev.(executor.FailedEvent); ok {
					failed = true
				}
			}
			if !failed {
				t.Fatal("missing failure")
			}
		})
	}
}
func TestCodexExecutionRejectsInvalidSettings(t *testing.T) {
	for _, change := range []func(*executor.ExecutorConfig){func(c *executor.ExecutorConfig) { c.Model = "" }, func(c *executor.ExecutorConfig) { c.Options["effort"] = "high\"\nother=true" }, func(c *executor.ExecutorConfig) { c.Options["auth"] = "x" }, func(c *executor.ExecutorConfig) { c.Invocation.Session.Principal = "" }} {
		cfg := sessionConfig()
		change(&cfg)
		factory := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return "/unused", nil })
		if _, err := factory(cfg); err == nil {
			t.Fatal("invalid invocation accepted")
		}
	}
}

func TestCodexSettingsWithoutCaptureAndConfigIsolation(t *testing.T) {
	binary, record := sessionFake(t, "answer")
	cfg := sessionConfig()
	cfg.Model = ""
	cfg.Invocation.Session = nil
	adapter, err := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Options["effort"] = "medium"
	cfg.Invocation.Session = &executor.NativeSessionRequest{}
	ch, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if _, ok := ev.(executor.NativeSessionEvent); ok {
			t.Fatal("capture was not requested")
		}
		if _, ok := ev.(executor.FailedEvent); ok {
			t.Fatal(ev)
		}
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "exec\n-c\napproval_policy=\"never\"\n-c\nsandbox_mode=\"workspace-write\"\n-c\nmodel_reasoning_effort=\"high\"\n-\n"
	if string(data) != want {
		t.Fatalf("argv=%q want=%q", data, want)
	}
}

func TestCodexSessionFailuresBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary, _ := sessionFake(t, `{"type":"thread.started","thread_id":"foreign"}`+"\n"+`{"type":"turn.completed"}`)
			cfg := sessionConfig()
			cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{Engine: "engine-a", SessionID: "native-a", AdapterVersion: "codex-json-v1", Principal: "author", PortabilityScope: "scope"}
			factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
			}
			adapter, err := factory(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			failed := false
			for ev := range ch {
				switch ev.(type) {
				case executor.CompleteEvent, executor.NativeSessionEvent:
					t.Fatal("mismatched session accepted", ev)
				case executor.FailedEvent:
					failed = true
				}
			}
			if !failed {
				t.Fatal("missing native failure")
			}
		})
	}
}

func TestCodexResumeBindingRefusedBeforeLaunchBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		for _, field := range []string{"id", "adapter", "engine", "principal", "scope"} {
			t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker]+"/"+field, func(t *testing.T) {
				binary, record := sessionFake(t, `{"type":"thread.started","thread_id":"native-a"}`)
				cfg := sessionConfig()
				prior := &coreexecutor.AffinitySession{Engine: "engine-a", SessionID: "native-a", AdapterVersion: nativeVersion, Principal: "author", PortabilityScope: "scope"}
				switch field {
				case "id":
					prior.SessionID = "-unsafe"
				case "adapter":
					prior.AdapterVersion = "foreign"
				case "engine":
					prior.Engine = "foreign"
				case "principal":
					prior.Principal = "foreign"
				case "scope":
					prior.PortabilityScope = "foreign"
				}
				cfg.Invocation.Session.Resume = prior
				factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
				if worker {
					factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
				}
				adapter, err := factory(cfg)
				var resume *executor.SessionResumeError
				if adapter != nil || !errors.As(err, &resume) || resume.Started || resume.Adapter != "codex" {
					t.Fatalf("resume preflight must fail closed before launch: adapter=%v error=%v", adapter, err)
				}
				if data, err := os.ReadFile(record); !os.IsNotExist(err) {
					t.Fatalf("rejected binding launched: %q %v", data, err)
				}
			})
		}
	}
}

func TestCodexNativeExitFailureDetailsBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "fake")
			script := "#!/bin/sh\nprintf 'native diagnostic' >&2\nexit 37\n"
			executortest.WriteFakeEngine(t, binary, script)
			cfg := sessionConfig()
			lookup := func(string) (string, error) { return binary, nil }
			factory := NewAdapterFactory(lookup)
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, lookup)
			}
			adapter, err := factory(cfg)
			if err != nil {
				t.Fatal(err)
			}
			events, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			failures := 0
			for event := range events {
				switch event := event.(type) {
				case executor.FailedEvent:
					failures++
					if !strings.Contains(event.Reason, "37") || !strings.Contains(event.Reason, "native diagnostic") {
						t.Errorf("native failure details masked: %s", event.Reason)
					}
					var logs string
					for _, e := range event.Evidence {
						logs += e.Content
					}
					if !strings.Contains(logs, "native diagnostic") {
						t.Errorf("stderr evidence lost: %#v", event)
					}
				case executor.NativeSessionEvent, executor.CompleteEvent:
					t.Errorf("failed native execution committed: %#v", event)
				}
			}
			if failures != 1 {
				t.Fatalf("failure count=%d", failures)
			}
		})
	}
}

func TestCodexCollectorFailureRetainsEvidence(t *testing.T) {
	binary := filepath.Clean(filepath.Join(t.TempDir(), "fake"))
	script := `#!/bin/sh
printf '%s\n' '{"type":"thread.started","thread_id":"native-a"}' '{"type":"item.completed","item":{"type":"agent_message","text":"partial answer"}}'
printf 'collector diagnostic' >&2
`
	executortest.WriteFakeEngine(t, binary, script)
	adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(sessionConfig())
	if err != nil {
		t.Fatal(err)
	}
	events, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for event := range events {
		if failure, ok := event.(executor.FailedEvent); ok {
			found = true
			var evidence string
			for _, e := range failure.Evidence {
				evidence += e.Content
			}
			if !strings.Contains(evidence, "partial answer") || !strings.Contains(evidence, "collector diagnostic") {
				t.Errorf("collector evidence lost: %#v", failure)
			}
		}
	}
	if !found {
		t.Fatal("collector accepted missing completion")
	}
}

func TestCodexNativeInprocessLiveTeeMatchesLegacy(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "native"}[native], func(t *testing.T) {
			dir := t.TempDir()
			release, binary := filepath.Join(dir, "release"), filepath.Join(dir, "fake")
			output := "printf live-answer\n"
			if native {
				output = "printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"native-a\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"live-answer\"}}'\n"
			}
			script := "#!/bin/sh\n" + output + "printf live-error >&2\nwhile [ ! -f \"${0%/*}/release\" ]; do sleep 0.01; done\n"
			if native {
				script += "printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
			}
			executortest.WriteFakeEngine(t, binary, script)
			stdoutR, stdoutW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stdoutR.Close(); _ = stdoutW.Close() }()
			stderrR, stderrW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stderrR.Close(); _ = stderrW.Close() }()
			oldOut, oldErr := os.Stdout, os.Stderr
			os.Stdout, os.Stderr = stdoutW, stderrW
			defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
			// In-process recipes share the host's stdout with CLI results and
			// MCP frames, so both live engine streams are mirrored on stderr.
			live := make(chan error, 1)
			go func() {
				var seen []byte
				b := make([]byte, 256)
				for !bytes.Contains(seen, []byte("live-answer")) || !bytes.Contains(seen, []byte("live-error")) {
					n, err := stderrR.Read(b)
					seen = append(seen, b[:n]...)
					if err != nil {
						live <- fmt.Errorf("stderr live output=%q: %w", seen, err)
						return
					}
				}
				live <- nil
			}()
			stdoutSeen := make(chan []byte, 1)
			go func() {
				b, _ := io.ReadAll(stdoutR)
				stdoutSeen <- b
			}()
			cfg := sessionConfig()
			if !native {
				cfg.Invocation = nil
			}
			adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				events, err := adapter.Execute(ctx, t.TempDir(), testQuest())
				if err == nil {
					for range events {
					}
				}
				done <- err
			}()
			received := 0
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			select {
			case err := <-live:
				received++
				if err != nil {
					t.Error(err)
				}
			case <-timer.C:
				t.Error("engine output was not live on stderr before process completion")
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := stdoutW.Close(); err != nil {
				t.Fatal(err)
			}
			if err := stderrW.Close(); err != nil {
				t.Fatal(err)
			}
			if received == 0 {
				<-live
			}
			if out := <-stdoutSeen; len(out) != 0 {
				t.Errorf("in-process engine output reached the host's stdout: %q", out)
			}
		})
	}
}

func TestCodexNativeTimeoutDetailsBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "fake")
			ready, timeoutSource := executortest.ReadinessTimeout(t)
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf 'timeout diagnostic' >&2\n"+ready)
			cfg := sessionConfig()
			lookup := func(string) (string, error) { return binary, nil }
			factory := NewAdapterFactory(lookup)
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, lookup)
			}
			adapter, err := factory(cfg)
			if err != nil {
				t.Fatal(err)
			}
			native := adapter.(*sessionExecutor)
			expected := DefaultConfig().Timeout
			if worker {
				expected = 0
			}
			if native.timeout != expected {
				t.Fatalf("default timeout changed: got=%s want=%s", native.timeout, expected)
			}
			native.timeout = 300 * time.Millisecond
			native.timeoutSource = timeoutSource
			events, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			failures := 0
			for event := range events {
				switch event := event.(type) {
				case executor.FailedEvent:
					failures++
					if !strings.Contains(event.Reason, "timed out") {
						t.Errorf("timeout masked: %s", event.Reason)
					}
					var logs string
					for _, e := range event.Evidence {
						logs += e.Content
					}
					if !strings.Contains(logs, "timeout diagnostic") {
						t.Errorf("timeout stderr evidence lost: %#v", event)
					}
				case executor.NativeSessionEvent, executor.CompleteEvent:
					t.Errorf("timed out native execution committed: %#v", event)
				}
			}
			if failures != 1 {
				t.Fatalf("failure count=%d", failures)
			}
		})
	}
}
