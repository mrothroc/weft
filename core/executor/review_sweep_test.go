package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReviewSweepLegacyCheckpointBinding(t *testing.T) {
	binding := eventTestBinding()
	store := &legacyProjectionStore{}
	sink := NewLegacyEventSink(binding, LegacyEventPorts{Checkpoints: store})
	cp := GateCheckpoint{TaskID: "other-task"}
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.deliverCheckpoint(t.Context(), RunEvent{Kind: "checkpoint_save", Payload: data}); !errors.Is(err, ErrInvalidRunBinding) {
		t.Fatalf("mismatched checkpoint task want ErrInvalidRunBinding, got %v", err)
	}
}

func TestReviewSweepExactRetryDefaults(t *testing.T) {
	binding := eventTestBinding()
	session, err := NewRunEventSession(binding, &eventTestSink{}, 15)
	if err != nil {
		t.Fatal(err)
	}
	e := RunEvent{
		SchemaVersion:   1,
		RunID:           binding.Run.RunID,
		Attempt:         binding.Run.Attempt,
		EventID:         "retry-defaults",
		Producer:        "host",
		Sequence:        15,
		LeaseGeneration: binding.Lease.Generation,
		Kind:            "progress",
		Payload:         json.RawMessage(`{"percentage":1}`),
	}
	first, err := session.Deliver(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	second, err := session.Deliver(t.Context(), e)
	if err != nil {
		t.Fatalf("identical retry rejected: %v", err)
	}
	if second.EventID != first.EventID || second.Sequence != first.Sequence {
		t.Fatal("retry did not return the prior receipt")
	}
	forged := e
	forged.Payload = json.RawMessage(`{"percentage":2}`)
	if _, err := session.Deliver(t.Context(), forged); err == nil {
		t.Fatal("changed payload retry admitted")
	}
}

func TestReviewSweepValidateTrimsNullPayload(t *testing.T) {
	e := RunEvent{
		SchemaVersion:   1,
		RunID:           "trim-run",
		Attempt:         1,
		EventID:         "trim-event",
		Producer:        "host",
		Sequence:        1,
		LeaseGeneration: "trim-generation",
		Kind:            "output_tail",
		Timestamp:       time.Now().UTC(),
		EvidenceLevel:   "host-observed",
		Durability:      "best-effort",
		Payload:         json.RawMessage(` null `),
	}
	if err := e.Validate(); err == nil {
		t.Fatal("whitespace null payload accepted")
	}
}

func TestReviewSweepSinkCheckpointStoreNilSession(t *testing.T) {
	if store := NewSinkCheckpointStore(nil, &legacyProjectionStore{}); store != nil {
		t.Fatal("nil session accepted")
	}
}

func TestReviewSweepManagedCompleteTypedError(t *testing.T) {
	binding := eventTestBinding()
	session, err := NewRunEventSession(binding, &eventTestSink{}, 15)
	if err != nil {
		t.Fatal(err)
	}
	source := &SinkTaskSource{session: session}
	payload := TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true}}
	ctx := withPreparedRunEvent(t.Context(), payload, workspaceResultEvidence{candidate: &WorkspaceResultRef{}})
	err = source.Complete(ctx, binding.Lease.Token, payload.Result)
	if err == nil {
		t.Fatal("managed complete without validated ref succeeded")
	}
	var sde *SinkDeliveryError
	if !errors.As(err, &sde) || sde.Kind != "terminal_outcome" {
		t.Fatalf("want SinkDeliveryError terminal_outcome, got %T %v", err, err)
	}
}

func TestReviewSweepRecoveryErrorRoot(t *testing.T) {
	if got := (&WorkspaceResultRecoveryError{Err: errors.New("boom")}).Error(); got != "workspace result recovery: boom" {
		t.Fatalf("empty root: %q", got)
	}
	if got := (&WorkspaceResultRecoveryError{RootDir: "/x", Err: errors.New("boom")}).Error(); got != `workspace result recovery at "/x": boom` {
		t.Fatalf("rooted: %q", got)
	}
}

func TestReviewWorktreeLockHonoursCancelledContext(t *testing.T) {
	common := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := lockWorktreeCommonDirectory(ctx, common); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(common, "weft-worktree.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock file created for cancelled context: %v", err)
	}
}

func TestReviewSweepRenewalRecordErrorNilCause(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil cause panicked: %v", r)
		}
	}()
	if got := (&workspaceRenewalRecordError{}).Error(); got != "workspace renewal record error" {
		t.Fatalf("got %q", got)
	}
}
