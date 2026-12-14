package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestPoolParkedImport(t *testing.T) {
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	run := executor.RunBinding{RunID: "target", PredecessorRunID: "source", Attempt: 1, Placement: "pool", ProviderAdmissionKey: "accepted-key", DispatchedAt: time.Now().UTC(), Lease: ref}
	binding := executor.LeaseBinding{Run: run, ExecutionID: "execution", TaskID: "task", Lease: ref}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	req := executor.ImportRequest{SourceRunID: "source", TargetRunID: "target", SourceRevision: 3}
	req.Scope.Subject.TaskRef = binding.TaskID
	calls := 0
	store := NewPoolRunStateStore(func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		calls++
		p, err := daemonproto.DecodeWorkerRunStateParams(raw)
		if err != nil || method != daemonproto.MethodWorkerRunState || p.Operation != daemonproto.ImportParked || p.RunContractVersion != 2 || p.Digest != executor.RunStateImportDigest(req) {
			t.Fatalf("import request %s: %v", raw, err)
		}
		receipt := executor.RunStateReceipt{RunID: run.RunID, Revision: uint64(calls), Digest: p.Digest}
		return json.Marshal(daemonproto.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: p.Version, Operation: p.Operation, Receipt: &receipt})
	}, binding)
	if _, err := store.Import(ctx, req); err != nil {
		t.Fatal(err)
	}
	var recovery *executor.RunStateRecoveryError
	if _, err := store.Import(ctx, req); !errors.As(err, &recovery) {
		t.Fatal("invalid acknowledgement", err)
	}
	req.SourceRunID = "other"
	if _, err := store.Import(ctx, req); err == nil || calls != 2 {
		t.Fatal("unbound predecessor reached provider")
	}
}
