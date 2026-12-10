package executor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestManagedEntryAttemptCancellationBeforePending(t *testing.T) {
	_, ws := resultFixture(t)
	lease := effectLease(ws)
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := WithLeaseBinding(t.Context(), LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, Lease: ws.ManagedIdentity.Lease})
	ctx = WithManagedEntryCheck(ctx, func(context.Context) error {
		cancel()
		return nil
	})
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		return gate.StageOutput{}, nil
	}}
	invocation := ExternalEffectInvocation{Required: true}
	if _, err := ExecuteObserved(ctx, attempt, engine, lease, ws, invocation); !errors.Is(err, context.Canceled) || engine.calls != 0 {
		t.Fatalf("cancelled attempt: calls=%d err=%v", engine.calls, err)
	}
	source := &flatProbeSource{}
	retry := WithManagedEntryCheck(ctx, func(context.Context) error { return nil })
	f := NewRunFinalizer(retry, RunFinalizerConfig{Lease: lease, Source: source})
	_, err := ExecuteObserved(retry, retry, engine, lease, ws, invocation)
	err = f.FinishRun(retry, err)
	if err != nil || source.escalations != 0 || engine.calls != 1 {
		t.Errorf("retry after cancellation: calls=%d escalations=%d err=%v", engine.calls, source.escalations, err)
	}
	r, readErr := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if readErr != nil || r.ExternalEffect.Status != "unchanged" || r.ExternalEffect.Ordinal != 1 {
		t.Fatalf("cancelled attempt left pending evidence: record=%+v err=%v", r, readErr)
	}
}

func TestManagedEntryBindingRequiredForGrant(t *testing.T) {
	t.Run("standalone", func(t *testing.T) {
		if err := confirmManagedEntry(t.Context(), LeaseRef{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing_grant_binding", func(t *testing.T) {
		_, ws := resultFixture(t)
		lease := effectLease(ws)
		engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
			return gate.StageOutput{}, nil
		}}
		_, err := ExecuteObserved(t.Context(), t.Context(), engine, lease, ws, ExternalEffectInvocation{Required: true})
		var loss *LeaseLostError
		var recovery *ExternalEffectRecoveryError
		if !errors.As(err, &loss) || loss.Loss.Lease != ws.ManagedIdentity.Lease || loss.Loss.Reason != LeaseLossRenewalUnavailable ||
			errors.As(err, &recovery) || engine.calls != 0 {
			t.Fatalf("unbound grant crossed entry fence: calls=%d err=%v", engine.calls, err)
		}
		r, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil || r.ExternalEffect.Status != "unstarted" || r.ExternalEffect.Ordinal != 0 {
			t.Fatalf("unbound grant changed evidence: record=%+v err=%v", r, err)
		}
	})
}
