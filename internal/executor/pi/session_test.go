package pi

import (
	"encoding/json"
	"errors"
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

func nativePiFake(t *testing.T) (string, string) {
	t.Helper()
	return nativePiFakeWithBeforeOutput(t, "")
}

func nativePiFakeWithBeforeOutput(t *testing.T, beforeOutput string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake")
	record := filepath.Join(dir, "argv")
	script := `#!/bin/sh
printf '%s\n' "$@" > '` + record + `'
pwd > '` + record + `.cwd'
cat > '` + record + `.stdin'
session=''; model=''
while [ "$#" -gt 0 ]; do
 case "$1" in
 --session) session="$2"; shift;;
 --model) model="$2"; shift;;
 esac
 shift
done
if [ -n "$session" ]; then
 if [ ! -s "$session" ]; then printf '{"type":"session","version":3,"id":"native-pi","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$PWD" > "$session"; fi
 printf '{"type":"model_change","provider":"fixture","modelId":"%s"}\n' "${model%:*}" >> "$session"
fi
` + beforeOutput + executortest.PiStreamScript(executortest.PiSuccess("answer"))
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return binary, record
}
func TestPiExecutionModelsAndSession(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary, record := nativePiFake(t)
			workspace, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			var resume *coreexecutor.AffinitySession
			var invocationID string
			for _, model := range []string{"model-a:high", "model-b:medium"} {
				cfg := executor.ExecutorConfig{Name: "engine-p", Model: model, Invocation: &executor.InvocationSettings{Session: retainedRequest(t, root, resume)}}
				factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
				if worker {
					factory = NewWorkerAdapterFactory(true, coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
				}
				adapter, err := factory(cfg)
				if err != nil {
					t.Fatal(err)
				}
				q := &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "- opaque prompt"}}
				binding := coreexecutor.LeaseBinding{
					Run: coreexecutor.RunBinding{RunID: "fixture-run"}, ExecutionID: "fixture-execution",
					Lease: coreexecutor.LeaseRef{Token: "fixture-lease", Generation: model},
				}
				ctx := coreexecutor.WithLeaseBinding(t.Context(), binding)
				ctx = coreexecutor.WithExecutionEvidenceCollector(ctx, binding, "engine-p", []int{coreexecutor.ExecutionEvidenceVersion})
				collector := coreexecutor.ExecutionEvidenceCollectorFromContext(ctx)
				ctx, finish := collector.Begin(ctx, "working", "engine-p")
				ch, err := adapter.Execute(ctx, workspace, q)
				if err != nil {
					t.Fatal(err)
				}
				var events []executor.Event
				for ev := range ch {
					if _, progress := ev.(executor.ProgressEvent); !progress {
						events = append(events, ev)
					}
				}
				finish(nil)
				evidence, err := collector.Build(binding)
				if err != nil {
					t.Fatal(err)
				}
				inv := evidence.Invocations[0]
				if *inv.SuccessfulCompletions != 1 || inv.InvocationID == invocationID {
					t.Fatal("session reuse inherited completion evidence")
				}
				invocationID = inv.InvocationID
				if len(events) != 2 {
					t.Fatalf("observation/completion: %#v", events)
				}
				ob, ok := events[0].(executor.NativeSessionEvent)
				if !ok || ob.Session.SessionID != "native-pi" || ob.Session.Digest == "" || ob.Session.Locator == "" {
					t.Fatalf("native session missing: %#v", events)
				}
				if _, ok := events[1].(executor.CompleteEvent); !ok {
					t.Fatalf("no completion: %#v", events)
				}
				if resume != nil && resume.Locator != ob.Session.Locator {
					t.Fatal("resume selected a different file")
				}
				resume = &ob.Session
				data, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
				want := []string{"--mode", "json"}
				if worker {
					want = append(want, "--approve")
				}
				want = append(want, "--model", model, "--session", ob.Session.Locator)
				if worker {
					want = append(want, "--", "- opaque prompt")
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("argv=%q want=%q", got, want)
				}
				cwd, err := os.ReadFile(record + ".cwd")
				if err != nil || strings.TrimSpace(string(cwd)) != workspace {
					t.Fatal(string(cwd), err)
				}
			}
		})
	}
}
func TestPiResumeHeaderRefusedBeforeLaunch(t *testing.T) {
	for _, fault := range []string{"valid", "missing", "corrupt", "id", "version", "cwd", "symlink", "mode", "digest", "partial", "timestamp"} {
		t.Run(fault, func(t *testing.T) {
			binary, record := nativePiFake(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			workspace, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			request := retainedRequest(t, root, nil)
			if err = os.MkdirAll(request.Directory, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(request.Directory, "session.jsonl")
			header := map[string]any{"type": "session", "version": 3, "id": "native-pi", "timestamp": "2026-10-20T00:00:00.000Z", "cwd": workspace}
			if fault == "id" {
				header["id"] = "foreign"
			}
			if fault == "version" {
				header["version"] = 99
			}
			if fault == "timestamp" {
				header["timestamp"] = "invalid"
			}
			if fault == "cwd" {
				header["cwd"] = root
			}
			data, err := json.Marshal(header)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "corrupt" {
				data = []byte("broken")
			}
			if fault != "missing" {
				if fault != "partial" {
					data = append(data, '\n')
				}
				if err = os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "symlink" {
				target := path + ".original"
				if err = os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "mode" {
				if err = os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			request.Resume = &coreexecutor.AffinitySession{Engine: "engine-p", AdapterVersion: "pi-session-v3", SessionID: "native-pi", Locator: path, Principal: "author", PortabilityScope: "scope"}
			cfg := executor.ExecutorConfig{Name: "engine-p", Model: "model-a:high", Invocation: &executor.InvocationSettings{Session: request}}
			if fault == "digest" {
				cfg.Invocation.Session.Resume.Digest = "wrong-digest"
			}
			adapter, err := NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ch, executeErr := adapter.Execute(t.Context(), workspace, &executor.Quest{})
			err = executeErr
			if fault == "valid" {
				if err != nil {
					t.Fatal("valid session refused", err)
				}
				for ev := range ch {
					if _, failed := ev.(executor.FailedEvent); failed {
						t.Fatal(ev)
					}
				}
				return
			}
			var refused *executor.SessionResumeError
			if !errors.As(err, &refused) {
				t.Fatal("not typed resume refusal", err)
			}
			if fault == "digest" && !strings.Contains(refused.Reason, "recorded digest") {
				t.Fatal("digest test refused for a different reason", refused)
			}
			if _, err = os.Stat(record); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid session launched", err)
			}
		})
	}
}

func TestPiSessionPostDrainHeaderAndModelFailures(t *testing.T) {
	for _, worker := range []bool{false, true} {
		for _, bad := range []string{`{"type":"model_change","provider":"","modelId":"x"}`, `broken`} {
			t.Run(bad+map[bool]string{false: "/inprocess", true: "/worker"}[worker], func(t *testing.T) {
				sourceBinary, _ := nativePiFake(t)
				script, err := os.ReadFile(sourceBinary)
				if err != nil {
					t.Fatal(err)
				}
				script = append(script, []byte("\nprintf '%s\\n' '"+bad+"' >> \"$session\"\n")...)
				binary := filepath.Clean(filepath.Join(t.TempDir(), "fake"))
				if err = os.WriteFile(binary, script, 0700); err != nil { //nolint:gosec // G703: binary is cleaned t.TempDir() plus a fixed filename, not user input.
					t.Fatal(err)
				}
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				cfg := executor.ExecutorConfig{Name: "engine-p", Model: "model-a:high", Invocation: &executor.InvocationSettings{Session: retainedRequest(t, root, nil)}}
				factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
				if worker {
					factory = NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
				}
				adapter, err := factory(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ch, err := adapter.Execute(t.Context(), t.TempDir(), &executor.Quest{})
				if err != nil {
					t.Fatal(err)
				}
				failed := false
				for ev := range ch {
					switch ev.(type) {
					case executor.CompleteEvent, executor.NativeSessionEvent:
						t.Fatal("invalid session completed", ev)
					case executor.FailedEvent:
						failed = true
					}
				}
				if !failed {
					t.Fatal("missing session failure")
				}
			})
		}
	}
}

func TestPiSessionDirectoryMustRemainOutsidePhysicalWorkspace(t *testing.T) {
	workspace := t.TempDir()
	physical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	request := retainedRequest(t, physical, nil)
	if _, err = prepareSession(request, workspace); err == nil {
		t.Fatal("session file allocated inside physical workspace")
	}
	if _, err = os.Stat(filepath.Join(physical, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal created retained directory in workspace", err)
	}
}

func TestNativeSessionFileOwnershipRejectsNegativeUID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if ownedByUID(info, -1) {
		t.Fatal("unknown effective user accepted")
	}
	if os.Geteuid() >= 0 && !ownedByUID(info, os.Geteuid()) {
		t.Fatal("current file owner refused")
	}
}

func TestPiNativeExitFailureDetailsBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "fake")
			script := "#!/bin/sh\nprintf 'native diagnostic' >&2\nexit 37\n"
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg := executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: retainedRequest(t, root, nil)}}
			lookup := func(string) (string, error) { return binary, nil }
			factory := NewAdapterFactory(lookup)
			if worker {
				factory = NewWorkerAdapterFactory(true, coreexecutor.VerbosityQuiet, lookup)
			}
			adapter, err := factory(cfg)
			if err != nil {
				t.Fatal(err)
			}
			events, err := adapter.Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "opaque prompt"}})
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

func TestPiNativeTimeoutDetailsBothSurfaces(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "fake")
			ready, timeoutSource := executortest.ReadinessTimeout(t)
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf 'timeout diagnostic' >&2\n"+ready)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg := executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: retainedRequest(t, root, nil)}}
			lookup := func(string) (string, error) { return binary, nil }
			factory := NewAdapterFactory(lookup)
			if worker {
				factory = NewWorkerAdapterFactory(true, coreexecutor.VerbosityQuiet, lookup)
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
			events, err := adapter.Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "opaque prompt"}})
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
