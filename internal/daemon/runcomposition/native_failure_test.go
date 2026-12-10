//go:build unix

package runcomposition_test

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/executor/executortest"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/codex"
)

func TestResumedNativeFailurePreservesDiagnostic(t *testing.T) {
	for _, tc := range []struct{ name, records, reason, message string }{
		{"model", `'{"type":"telemetry","model":"wrong-model"}'`, "NATIVE_MODEL_MISMATCH", "wrong-model"},
		{"identity", `'{"type":"thread.started","thread_id":"wrong-session"}'`, "NATIVE_SESSION_ID_INVALID", "native session id"},
		{"turn", `'{"type":"turn.failed","error":{"message":"turn denied sentinel"}}'`, "NATIVE_TURN_FAILED", "turn denied sentinel"},
		{"malformed", `'not-json'`, "NATIVE_OUTPUT_INVALID", "malformed native stdout"},
		{"incomplete", `'{"type":"thread.started","thread_id":"author-session"}'`, "NATIVE_COMPLETION_MISSING", "completion missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := nativeComposition(t, executionTwoStates)
			binary := filepath.Join(t.TempDir(), "codex")
			script := `#!/bin/sh
set -eu
cat >/dev/null
case "$*" in *resume*)
 printf 'committed result' > result.txt
 git add result.txt
 git commit -qm 'engine result'
 printf 'inspection material' > dirty.txt
 printf '%s\n' ` + tc.records + `
 exit 0;; esac
printf '%s\n' '{"type":"thread.started","thread_id":"author-session"}' '{"type":"turn.completed"}'
`
			executortest.WriteFakeEngine(t, binary, script)
			f.deps.Registry.RegisterAdapter("codex", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
			out, err := f.run(t)
			for _, receipt := range out.Observation.Events {
				if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
					t.Logf("terminal payload: %s", receipt.Event.Payload)
				}
			}
			t.Logf("persisted termination: %+v", f.record(t, out.RunID).StageVisits[1].Termination)
			if tc.name != "turn" {
				assertSessionEscalation(t, out, err, tc.reason)
			} else if out.Observation.Terminal.Kind != executor.TerminalReportFail || !out.Observation.Terminal.Confirmed {
				t.Fatal("native turn failure was not a single Fail", err)
			}
			state := f.record(t, out.RunID)
			visit := state.StageVisits[len(state.StageVisits)-1]
			raw, e := json.Marshal(visit.Termination)
			if e != nil {
				t.Fatal(e)
			}
			if visit.Status != "aborted" || !strings.Contains(string(raw), tc.reason) || !strings.Contains(string(raw), tc.message) {
				t.Errorf("termination lost cause: %s", raw)
			}
			found := false
			for _, r := range out.Observation.Events {
				if r.Event != nil && r.Event.Kind == "terminal_outcome" {
					found = strings.Contains(string(r.Event.Payload), tc.message)
				}
			}
			if !found {
				t.Error("terminal payload lost adapter message")
			}
			if out.Result == nil || out.Result.HeadCommit == "" {
				t.Fatal("failed run lost engine commit", out.Result)
			}
			cmd := exec.Command("git", "--git-dir="+out.Result.RepositoryLocator, "rev-parse", out.Result.RefName)
			head, e := cmd.Output()
			if e != nil {
				t.Fatal(e)
			}
			if strings.TrimSpace(string(head)) != out.Result.HeadCommit {
				t.Fatalf("head=%s result=%+v", head, out.Result)
			}
			if state.AffinitySessions["alpha"].SessionID != "author-session" || visit.Output.Digest != "" {
				t.Fatal("failed stage altered continuity", visit)
			}
			if tc.name != "turn" && out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
				t.Fatal(out.Observation.Terminal)
			}
		})
	}
}
