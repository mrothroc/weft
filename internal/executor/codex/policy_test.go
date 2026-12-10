package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestCodexLaunchPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, sandbox string
		worker        bool
		native        string
	}{
		{name: "worker", worker: true},
		{name: "in_process", sandbox: "danger-full-access"},
		{name: "worker_fresh", worker: true, native: "fresh", sandbox: "workspace-write"},
		{name: "in_process_fresh", native: "fresh"},
		{name: "worker_resume", worker: true, native: "resume", sandbox: "read-only"},
		{name: "in_process_resume", native: "resume", sandbox: "read-only"},
		{name: "settings_without_capture", worker: true, native: "settings"},
		{name: "worker_invalid", worker: true, sandbox: "invalid"},
		{name: "in_process_invalid", sandbox: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			binary, argv := filepath.Join(root, "codex"), filepath.Join(root, "argv")
			executortest.WriteFakeEngine(t, binary, `#!/bin/sh
printf '%s\n' "$@" > "${0%/*}/argv"
cat >/dev/null
printf '%s\n' '{"type":"thread.started","thread_id":"native-a"}' '{"type":"turn.completed"}'
`)
			cfg := executor.ExecutorConfig{Name: "engine-a", Model: "model-a", Sandbox: tc.sandbox}
			if tc.native != "" {
				cfg.Invocation = sessionConfig().Invocation
			}
			if tc.native == "settings" {
				cfg.Invocation.Session = nil
			}
			if tc.native == "resume" {
				cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{Engine: "engine-a", SessionID: "native-a", AdapterVersion: nativeVersion, Principal: "author", PortabilityScope: "scope"}
			}
			problem := executePolicyFixture(t, binary, cfg, tc.worker)
			if tc.sandbox == "invalid" {
				if _, err := os.Stat(argv); !os.IsNotExist(err) || !strings.Contains(problem, "unsupported codex sandbox") {
					t.Fatalf("invalid sandbox reached launch or had no refusal: %q, stat %v", problem, err)
				}
				return
			}
			if problem != "" {
				t.Fatal(problem)
			}
			got := recordedCodexArgs(t, argv)
			mode := tc.sandbox
			if mode == "" {
				mode = "workspace-write"
			}
			for _, keyValue := range []string{`approval_policy="never"`, `sandbox_mode="` + mode + `"`} {
				key, _, _ := strings.Cut(keyValue, "=")
				var overrides []string
				for i := 1; i < len(got); i++ {
					if got[i-1] == "-c" && strings.HasPrefix(got[i], key+"=") {
						overrides = append(overrides, got[i])
					}
				}
				if len(overrides) != 1 || overrides[0] != keyValue {
					t.Errorf("want exactly one -c %s, found %q in %q", keyValue, overrides, got)
				}
			}
			if len(got) < 2 || got[0] != "exec" || got[len(got)-1] != "-" {
				t.Fatalf("unexpected command or stdin marker: %q", got)
			}
			if tc.native == "resume" && (len(got) < 3 || got[1] != "resume" || got[2] != "native-a") {
				t.Fatalf("expected resumed launch: %q", got)
			}
		})
	}
}

func executePolicyFixture(t *testing.T, binary string, cfg executor.ExecutorConfig, worker bool) string {
	t.Helper()
	lookup := func(string) (string, error) { return binary, nil }
	factory := NewAdapterFactory(lookup)
	if worker {
		factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, lookup)
	}
	adapter, err := factory(cfg)
	if err != nil {
		return err.Error()
	}
	quest := testQuest()
	quest.Credentials.TaskToken = "fixture-task-secret"
	events, err := adapter.Execute(t.Context(), t.TempDir(), quest)
	if err != nil {
		return err.Error()
	}
	var problem string
	var complete bool
	for event := range events {
		switch ev := event.(type) {
		case executor.FailedEvent:
			problem = ev.Reason
		case executor.CompleteEvent:
			complete = true
		}
	}
	if problem == "" && !complete {
		return "engine did not complete"
	}
	return problem
}

func TestCodexMinimumVersion(t *testing.T) {
	for _, tc := range []struct {
		name, script, want string
	}{
		{"below", "echo 'codex-cli 0.171.9'", "found 0.171.9"},
		{"equal", "echo 'codex-cli 0.172.0'", ""},
		{"above", "echo 'codex-cli 0.173.0'", ""},
		{"unparsable", "echo 'unknown version 0.999.0'", "found unknown"},
		{"truncated", "printf 'codex-cli 0.172.0+%0300d\\n' 0", "found unknown"},
		{"probe_failure", "exit 2", "found unknown"},
		{"probe_timeout", "sleep 30", "timed out"},
	} {
		for _, worker := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/worker=%t", tc.name, worker), func(t *testing.T) {
				root := t.TempDir()
				binary := filepath.Join(root, "codex")
				t.Setenv("CODEX_API_KEY", "fixture-api-secret")
				writeVersionFixture(t, binary, tc.script)
				problem := executePolicyFixture(t, binary, executor.ExecutorConfig{}, worker)
				_, err := os.Stat(filepath.Join(root, "launched"))
				if tc.want == "" {
					if problem != "" || err != nil {
						t.Fatalf("supported binary refused: %q, launch marker: %v", problem, err)
					}
				} else if !strings.Contains(problem, tc.want) || !strings.Contains(problem, "requires at least 0.172.0") ||
					!strings.Contains(problem, "Upgrade Codex") || !os.IsNotExist(err) {
					t.Fatalf("want pre-launch refusal %q, got %q, launch marker: %v", tc.want, problem, err)
				} else {
					t.Log(problem)
				}
			})
		}
	}
}

func TestCodexVersionRefusesResume(t *testing.T) {
	for _, worker := range []bool{true, false} {
		t.Run(fmt.Sprintf("worker=%t", worker), func(t *testing.T) {
			root := t.TempDir()
			binary := filepath.Join(root, "codex")
			writeVersionFixture(t, binary, "echo 'codex-cli 0.171.9'")
			cfg := sessionConfig()
			cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{
				Engine: "engine-a", AdapterVersion: nativeVersion, SessionID: "native-a",
				Principal: "author", PortabilityScope: "scope",
			}
			problem := executePolicyFixture(t, binary, cfg, worker)
			_, err := os.Stat(filepath.Join(root, "launched"))
			if !strings.Contains(problem, "found 0.171.9") || !os.IsNotExist(err) {
				t.Fatalf("old binary reached resume: %q, launch marker: %v", problem, err)
			}
		})
	}
}

func TestCodexVersionCacheIdentity(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "codex")
	log := filepath.Join(root, "probes")
	writeVersionFixture(t, binary, "echo 'codex-cli 0.172.0'")
	for range 2 {
		if problem := executePolicyFixture(t, binary, executor.ExecutorConfig{}, true); problem != "" {
			t.Fatal(problem)
		}
	}
	assertProbeCount := func(want int) {
		t.Helper()
		got, err := os.ReadFile(log)
		if err != nil || strings.Count(string(got), "\n") != want {
			t.Fatalf("want %d version probes, got %q, %v", want, got, err)
		}
	}
	assertProbeCount(1)
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	changedTime := info.ModTime().Add(time.Second)
	if err := os.Chtimes(binary, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	if problem := executePolicyFixture(t, binary, executor.ExecutorConfig{}, false); problem != "" {
		t.Fatal(problem)
	}
	assertProbeCount(2)

	replacement := filepath.Join(root, "replacement")
	writeVersionFixture(t, replacement, "echo 'codex-cli 0.171.9'")
	if err := os.Chtimes(replacement, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, binary); err != nil {
		t.Fatal(err)
	}
	if problem := executePolicyFixture(t, binary, executor.ExecutorConfig{}, true); !strings.Contains(problem, "found 0.171.9") {
		t.Fatalf("old replacement inherited prior verdict: %q", problem)
	}
	assertProbeCount(3)
}

func writeVersionFixture(t *testing.T, binary, versionCommand string) {
	t.Helper()
	executortest.WriteFakeExecutable(t, binary, `#!/bin/sh
if [ "$1" = --version ]; then
  [ "$#" -eq 1 ] && [ -z "${CODEX_API_KEY:-}${WEFT_TASK_TOKEN:-}" ] || exit 7
  if IFS= read -r prompt; then exit 8; fi
  printf 'probe\n' >> "${0%/*}/probes"
  `+versionCommand+`
  exit
fi
printf 'launched\n' > "${0%/*}/launched"
cat >/dev/null
echo 'done'
`)
}
