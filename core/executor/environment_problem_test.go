package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type environmentEngine struct {
	calls     int
	transient bool
}

func (e *environmentEngine) Execute(context.Context, TaskLease, *Workspace) (gate.StageOutput, error) {
	e.calls++
	if e.transient && e.calls == 1 {
		return gate.StageOutput{}, errors.New("529 overloaded")
	}
	return gate.StageOutput{Data: "429"}, fmt.Errorf("wrapped: %w", &EnvironmentProblemError{Problem: EnvironmentProblem{Kind: "missing_input", Detail: "file absent"}})
}

type environmentSource struct {
	stubTaskSource
	reports int
}

func (s *environmentSource) Fail(ctx context.Context, token, reason string) error {
	s.reports++
	return s.stubTaskSource.Fail(ctx, token, reason)
}

func TestEnvironmentProblemFlatAndRetry(t *testing.T) {
	for _, tt := range []struct {
		name          string
		retry, refuse bool
		want          int
	}{
		{"initial", false, false, 1}, {"retry", true, false, 2}, {"refused", false, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := &environmentSource{}
			if tt.refuse {
				src.failErr = errors.New("report refused")
			}
			engine := &environmentEngine{transient: tt.retry}
			gates := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
			rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, engine, gates, src)
			rt.transientRetryMax = 3
			waits := 0
			rt.retryWaitFunc = func(context.Context, time.Duration) error { waits++; return nil }
			err := rt.Run(t.Context())
			if engine.calls != tt.want || waits != tt.want-1 || gates.callIdx != 0 {
				t.Errorf("attempts=%d waits=%d gates=%d", engine.calls, waits, gates.callIdx)
			}
			if src.reports != 1 || src.failReason != "ENVIRONMENT_PROBLEM/v1 missing_input file absent" || src.escalated || src.completed {
				t.Errorf("wrong terminal: %+v", src)
			}
			var terminal *TerminalReportError
			var handled *HandledRunError
			if tt.refuse {
				if !errors.As(err, &terminal) || !errors.Is(err, src.failErr) || rt.finalizer.Receipt().Confirmed {
					t.Fatalf("refusal: %v", err)
				}
			} else if !errors.As(err, &handled) || handled.Reason != "ENVIRONMENT_PROBLEM" {
				t.Fatalf("outcome: %v", err)
			}
		})
	}
}

func TestEnvironmentProblemErrorSafe(t *testing.T) {
	err := &EnvironmentProblemError{Problem: EnvironmentProblem{Kind: "credential", Detail: strings.Repeat("private", 3)}}
	if err.Error() != "ENVIRONMENT_PROBLEM" {
		t.Error("unsafe error text")
	}
}

func TestEnvironmentProblemCodec(t *testing.T) {
	for _, kind := range []string{"missing_input", "credential", "tool_failure", "other"} {
		p := EnvironmentProblem{Kind: kind, Detail: "file α  absent"}
		reason := p.FailureReason()
		if reason != "ENVIRONMENT_PROBLEM/v1 "+kind+" file α  absent" {
			t.Error(reason)
		}
		framed, err := AppendArtifactRecovery(reason, &ArtifactRecovery{Version: 1, RunID: "run", Stage: "stage", Visit: 1, WorkspaceID: "workspace", WorkspaceRoot: t.TempDir(), Disposition: WorktreeRecoveryUnsettled, Validation: "unvalidated", Outputs: []ArtifactRecoveryOutput{{Name: "result", Path: ".weft/artifacts/result.md", Observation: "unknown"}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{reason, framed} {
			if got, ok := EnvironmentProblemFromReason(s); !ok || got != p {
				t.Errorf("read back: %+v", got)
			}
		}
	}
	prefix := "ENVIRONMENT_PROBLEM/v1 other "
	if _, ok := EnvironmentProblemFromReason(prefix + strings.Repeat("α", 512)); !ok {
		t.Fatal("valid boundary rejected")
	}
	for _, s := range []string{"failure", "x " + prefix + "text", "ENVIRONMENT_PROBLEM/v2 other detail", "ENVIRONMENT_PROBLEM/v1 invalid detail", prefix + "  ", prefix + "a\nb", prefix + "a\u2028b", prefix + "a\u202eb", prefix + "a\x00b", prefix + "\xff", prefix + strings.Repeat("α", 513), prefix + "x\nWEFT_ARTIFACT_RECOVERY_V1:1\n"} {
		if _, ok := EnvironmentProblemFromReason(s); ok {
			t.Errorf("accepted invalid reason %q", s)
		}
	}
}

func TestEnvironmentProblemFinalization(t *testing.T) {
	src := &environmentSource{}
	var prepared Finalization
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: newTestLease(), Source: src, PrepareState: func(_ context.Context, v Finalization) error { prepared = v; return nil }})
	err := f.FinalizeEnvironmentProblem(t.Context(), EnvironmentProblem{Kind: "other", Detail: "unavailable"}, true)
	var handled *HandledRunError
	if !errors.As(err, &handled) || !f.Receipt().Confirmed || prepared.Diagnostic == nil || *prepared.Diagnostic != (FailureDiagnostic{Reason: "ENVIRONMENT_PROBLEM/other", Message: "unavailable"}) || !prepared.CleanupErrorsFatal {
		t.Fatalf("finalization: %+v %v", prepared, err)
	}
	if src.reports != 1 || prepared.Payload.Kind != TerminalReportFail || src.failReason != prepared.Payload.Reason {
		t.Error("delivery diverged from preparation")
	}
}

func TestEnvironmentProblemMalformedAdapter(t *testing.T) {
	src := &environmentSource{}
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: newTestLease(), Source: src})
	err := f.FinalizeEnvironmentProblem(t.Context(), EnvironmentProblem{Kind: "unknown", Detail: "sensitive"}, false)
	var handled *HandledRunError
	if !errors.As(err, &handled) || handled.Reason != EscalationReasonEngineCrash || src.reports != 1 || src.failReason != "invalid environment report" {
		t.Fatal("malformed adapter value escaped into the terminal")
	}
}
