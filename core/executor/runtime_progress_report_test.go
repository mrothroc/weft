package executor

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

func TestRuntimeProgressFailures(t *testing.T) {
	for _, path := range []string{"revision", "engine_retry", "gate_retry"} {
		for _, outcome := range []string{"refused", "unavailable"} {
			for _, terminalRefused := range []bool{false, true} {
				name := path + "/" + outcome
				if terminalRefused {
					name += "/terminal_refused"
				}
				t.Run(name, func(t *testing.T) {
					cause := errors.New("progress write rejected")
					source := &reportTestSource{stubTaskSource: stubTaskSource{progressErr: reportMarker{outcome, cause}}}
					terminalCause := errors.New("Fail unconfirmed")
					if terminalRefused {
						source.failErr = terminalCause
					}
					prov := &reportTestProvisioner{root: t.TempDir()}
					engine := &stubEngine{}
					gates := &stubGateRunner{results: []gate.RunResult{{Accepted: false}}}
					if path == "engine_retry" {
						engine.executeErr = errors.New("529 overloaded")
					}
					if path == "gate_retry" {
						gates.err = context.DeadlineExceeded
					}
					lease := newTestLease()
					lease.Contract.RevisionBudget = 2
					rt := NewRunnerRuntime(lease, prov, engine, gates, source)
					waits := 0
					rt.retryWaitFunc = func(context.Context, time.Duration) error { waits++; return nil }
					store := newMockCheckpointStore()
					rt.SetCheckpointStore(store)
					if err := store.SaveCheckpoint(context.Background(), BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
						t.Fatal(err)
					}
					err := rt.Run(context.Background())
					var progress *ProgressReportError
					if !errors.As(err, &progress) || progress.Outcome != outcome || !errors.Is(err, cause) {
						t.Fatalf("progress outcome lost: %v", err)
					}
					if !reflect.DeepEqual(source.calls, []string{"fail"}) || engine.callCount != 1 || waits != 0 || !strings.Contains(source.failReason, "PROGRESS_REPORT_"+strings.ToUpper(outcome)) {
						t.Fatalf("progress failure continued or misreported: reports=%v executions=%d waits=%d reason=%s", source.calls, engine.callCount, waits, source.failReason)
					}
					if terminalRefused {
						assertReportOutcome(t, err, "fail", terminalCause)
						if prov.cleaned || store.deleteCount != 0 {
							t.Error("unaccepted Fail destroyed recovery")
						}
					} else {
						assertReportOutcome(t, err, "fail", nil)
						if !prov.cleaned || store.deleteCount != 1 {
							t.Error("accepted Fail did not clean recovery")
						}
					}
				})
			}
		}
	}
}

func TestRuntimeTerminalProgressCauseDoesNotReportAgain(t *testing.T) {
	cause := &ProgressReportError{Outcome: "unavailable", Err: errors.New("report backend unavailable")}
	source := &reportTestSource{stubTaskSource: stubTaskSource{completeErr: cause}}
	rt := NewRunnerRuntime(newTestLease(), &reportTestProvisioner{root: t.TempDir()}, &stubEngine{}, &stubGateRunner{}, source)
	err := rt.Run(context.Background())
	assertReportOutcome(t, err, "complete", cause)
	if !reflect.DeepEqual(source.calls, []string{"complete"}) {
		t.Fatalf("terminal cause triggered secondary reporting: %v", source.calls)
	}
}
