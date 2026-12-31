//go:build unix

package runcomposition_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestCommittedImplementEnvironmentReport(t *testing.T) {
	wf := strings.Replace(executionTwoStates, "executor_action: apply", "executor_action: implement", 1) + `gate_bindings:
 - {transition: {from: beta, to: omega}, gate: verification, auto: true}
gates: {verification: {}}
`
	for _, tc := range []struct {
		name, message string
		calls         int
	}{
		{"report", "ENVIRONMENT_PROBLEM/v1 other Sandbox denied loopback binding", 0},
		{"summary", "Sandbox denied loopback binding", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := nativeComposition(t, wf)
			binary := filepath.Join(t.TempDir(), "codex")
			executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
cat >/dev/null
message=ready
case "$*" in *resume*)
 printf 'result' > result.txt
 git add result.txt
 git commit -qm 'fixture result'
 message='`+tc.message+`'
esac
printf '%s\n' '{"type":"thread.started","thread_id":"author-session"}' '{"type":"item.completed","item":{"type":"agent_message","text":"'"$message"'"}}' '{"type":"turn.completed"}'
`)
			f.deps.Registry.RegisterAdapter("codex", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
			out, err := runImplementFixture(t, f)
			if out.Observation == nil || out.Result == nil || out.Result.HeadCommit == "" {
				t.Fatalf("missing committed result: %+v, %v", out, err)
			}
			data, e := exec.Command("git", "--git-dir="+out.Result.RepositoryLocator, "show", out.Result.RefName+":result.txt").Output()
			if e != nil || string(data) != "result" {
				t.Fatalf("commit %s: %q, %v", out.Result.HeadCommit, data, e)
			}
			terminal := out.Observation.Terminal
			t.Logf("head=%s terminal=%+v verification calls=%d", out.Result.HeadCommit, terminal, f.gates.calls)
			if !terminal.Confirmed || f.gates.calls != tc.calls {
				t.Fatalf("want confirmed terminal and %d verification calls", tc.calls)
			}
			if tc.calls == 0 {
				if name, code := dispatch.ClassifyOutcome(out, err); terminal.Kind != executor.TerminalReportFail || name != "environment_problem" || code != 5 {
					t.Fatalf("expected environment failure: %+v", terminal)
				}
			} else if err != nil || terminal.Kind != executor.TerminalReportComplete {
				t.Fatalf("control failed: %+v %v", terminal, err)
			}
		})
	}
}

// These synchronous fixture scripts spawn no persistent children.
func runImplementFixture(t *testing.T, f *nativeCompositionFixture) (dispatch.DispatchOutcome, error) {
	t.Helper()
	ctx := execproc.WithProcessIdentityProbe(t.Context(), cacheFixtureProbe{})
	return dispatch.NewService(f.deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
}
