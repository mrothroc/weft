package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestProcessRecoveryOldWorkerRefusedBeforeGrant(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	_, err := f.b.handleLease(context.Background(), []byte(`{"run_contract_version":2}`))
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != public.ErrorKindProcessDrainRequired {
		t.Fatal("old worker was not refused before grant", err)
	}
}

func TestProcessRecoveryRecordHandlerCustody(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	binding := executor.LeaseBinding{TaskID: f.lease.TaskID, ExecutionID: f.lease.ExecutionID, Lease: executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}, Run: f.lease.Run}
	p := public.WorkerProcessRecordParams{Version: 1, Binding: binding, Host: processRecoveryFixtureHost(t), Record: public.ProcessLaunchRecord{Nonce: "recovery-launch", Phase: "launch_pending"}}
	raw := redispatchRaceMustCall(t, f.b.handleProcessRecord, p)
	if _, err := public.DecodeWorkerProcessRecordResult(raw); err != nil {
		t.Fatal(err)
	}
	n := uint64(0)
	p.Record = public.ProcessLaunchRecord{Nonce: "recovery-launch", Phase: "finished", Evidence: &execproc.ProcessEvidence{Nonce: "recovery-launch", NotStarted: true, DrainKnown: true}, Uncertainty: "none", OutageCount: &n}
	redispatchRaceMustCall(t, f.b.handleProcessRecord, p)
	drain := public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*p.Record.Evidence}}
	redispatchRaceMustCall(t, f.b.handleFail, public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT", ProcessDrain: &drain})
	raw = redispatchRaceMustCall(t, f.b.handleWorkerList, host.WorkerListParams{IncludeProcessDrains: true, IncludeProcessRecovery: true})
	listed, err := host.DecodeWorkerListResultForRecovery(raw)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, worker := range listed.Workers {
		for _, status := range worker.ProcessDrains {
			if status.Recovery == nil || len(status.Recovery.Launches) != 1 || status.Recovery.Launches[0].Phase != "finished" {
				t.Fatal("listing lost durable final launch")
			}
			count++
		}
	}
	if count != 1 {
		t.Fatal("hold missing from recovery listing", count)
	}
	// Dropping the volatile capture must leave exact frozen-phase replay usable.
	f.b.mu.Lock()
	delete(f.b.executions, binding.ExecutionID)
	f.b.mu.Unlock()
	replayRaw := redispatchRaceMustCall(t, f.b.handleProcessRecord, p)
	replay, err := public.DecodeWorkerProcessRecordResult(replayRaw)
	if err != nil || !replay.Replayed {
		t.Fatal("frozen phase retry needed volatile capture", err)
	}
	p.Record = public.ProcessLaunchRecord{Nonce: "new-after-freeze", Phase: "launch_pending"}
	if _, err = f.b.handleProcessRecord(t.Context(), redispatchRaceJSON(t, p)); err == nil {
		t.Fatal("cold record replay admitted a new launch")
	}
}

func TestProcessRecoveryCaptureFailureKind(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := verifyProcessRecoveryHost(ctx, public.ProcessHostIdentity{})
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != public.ErrorKindProcessRecoveryOriginCaptureFailed {
		t.Fatalf("failed capture was not classified separately from origin mismatch: %v", err)
	}
}

func TestProcessRecoveryNativeOriginRefusalKinds(t *testing.T) {
	want := public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	otherBoot := want
	otherBoot.BootID = strings.Repeat("c", 64)
	versioned := want
	versioned.DerivationVersion = public.ProcessHostDerivationDarwinBootSessionUUID
	timeout := errors.Join(context.DeadlineExceeded, errors.New("private-capture-diagnostic"))
	for _, tc := range []struct {
		name       string
		actual     public.ProcessHostIdentity
		captureErr error
		kind       string
	}{
		{"matching", want, nil, ""},
		{"capture_failed", public.ProcessHostIdentity{}, timeout, public.ErrorKindProcessRecoveryOriginCaptureFailed},
		{"mismatched_boot", otherBoot, nil, public.ErrorKindProcessRecoveryOriginMismatch},
		{"incompatible_derivation", versioned, nil, public.ErrorKindProcessRecoveryOriginUnverifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyProcessRecoveryHostFrom(t.Context(), want, func(context.Context) (public.ProcessHostIdentity, error) {
				return tc.actual, tc.captureErr
			})
			if tc.kind == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var refusal interface {
				ErrorKind() string
				ErrorCode() string
			}
			if !errors.As(err, &refusal) || refusal.ErrorKind() != tc.kind || refusal.ErrorCode() != "UNAUTHORIZED" {
				t.Fatalf("expected %q UNAUTHORIZED, got %v", tc.kind, err)
			}
			if tc.captureErr != nil && (!errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "private-capture-diagnostic")) {
				t.Fatal("capture cause was lost or disclosed on the wire")
			}
		})
	}
}

func TestProcessRecoverySavedGrantRefusesIncompatibleDerivation(t *testing.T) {
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	ctx := t.Context()
	legacy := public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{
		AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID: "resume-task", ProjectRoot: root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`),
	}); err != nil {
		t.Fatal(err)
	}
	issued, err := b.leasePrepared(sqlite.WithProcessRecoverySelection(ctx, legacy), b.snapshotBinding(), host.WorkerRunContractVersion)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := public.DecodeWorkerLeaseForRecovery(issued)
	if err != nil || lease.ProcessHost != legacy {
		t.Fatal("fixture did not issue the legacy grant", err)
	}
	cp := executor.GateCheckpoint{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration,
		ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour), GateNames: []string{"inspect"}}
	checkpoints := sqlite.NewSQLiteCheckpointStore(store.DB())
	if err := checkpoints.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	p := host.WorkerResolveRunBindingParams{
		RunContractVersion: host.WorkerRunContractVersion, ExecutionID: cp.ExecutionID, Lease: lease.Run.Lease,
		ProcessDrainVersion: public.ProcessDrainRecoveryVersion, ProcessHost: legacy,
	}
	resolve := func(p host.WorkerResolveRunBindingParams) (json.RawMessage, error) {
		scoped, done := b.beginWorkerRequest(ctx)
		defer done()
		return b.resolveVerifiedRunBinding(scoped, p)
	}
	if _, err := resolve(p); err != nil {
		t.Fatal("legacy same-origin control failed to bind the saved grant", err)
	}
	p.ProcessHost.DerivationVersion = public.ProcessHostDerivationDarwinBootSessionUUID
	raw, err := resolve(p)
	var kind interface{ ErrorKind() string }
	if raw != nil || !errors.As(err, &kind) || kind.ErrorKind() != public.ErrorKindProcessRecoveryOriginUnverifiable {
		t.Fatalf("saved grant did not refuse unverifiable origin: %v", err)
	}
	retained, err := checkpoints.LoadCheckpoint(ctx, cp.TaskID)
	if err != nil || retained == nil || retained.ExecutionID != cp.ExecutionID || retained.LeaseGeneration != cp.LeaseGeneration {
		t.Fatal("unverifiable grant lost checkpoint", err)
	}
}
