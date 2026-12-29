package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type eventRetentionProvider struct {
	root  string
	trace *[]string
	ready bool
}

func (p *eventRetentionProvider) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return &Workspace{ID: "retention-workspace", RootDir: p.root}, nil
}
func (p *eventRetentionProvider) RecordWorkspaceDisposition(_ context.Context, ws *Workspace, value string) error {
	if ws.ID != "retention-workspace" || ws.RootDir != p.root {
		return errors.New("wrong disposition workspace")
	}
	*p.trace = append(*p.trace, "disposition:"+value)
	p.ready = value == WorktreeCleanupReady
	return nil
}
func (p *eventRetentionProvider) Cleanup(_ context.Context, ws *Workspace) error {
	if !p.ready || ws.RootDir != p.root {
		return errors.New("cleanup without admitted disposition")
	}
	*p.trace = append(*p.trace, "cleanup")
	return os.Remove(ws.RootDir)
}

type eventRetentionSource struct {
	stubTaskSource
	trace *[]string
}

func (s *eventRetentionSource) Fail(ctx context.Context, token, reason string) error {
	*s.trace = append(*s.trace, "fail")
	return s.stubTaskSource.Fail(ctx, token, reason)
}

type eventRetentionStore struct {
	CheckpointStore
	trace *[]string
}

func (s *eventRetentionStore) DeleteCheckpoint(context.Context, string) error {
	*s.trace = append(*s.trace, "clear")
	return nil
}

func TestEventSessionPostConfirmationRetention(t *testing.T) {
	for _, arm := range []string{"confirmed_fail_origin", "confirmed_fail_prepared", "pre_confirmation", "lost_authority", "unconfirmed_terminal", "ordinary_positive", "without_frozen_context", "disposition_refused"} {
		t.Run(arm, func(t *testing.T) {
			var trace []string
			binding := eventTestBinding()
			binding.TaskID = "retention-task"
			binding.ExecutionID = "retention-execution"
			owner := NewTerminalOutcomeLatch(binding)
			ctx := WithTerminalOutcomeLatch(WithLeaseBinding(t.Context(), binding), owner)
			root := filepath.Join(t.TempDir(), "workspace")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			provider := &eventRetentionProvider{root: root, trace: &trace}
			physical := &eventRetentionSource{stubTaskSource: stubTaskSource{progressErr: &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("progress refused")}}, trace: &trace}
			if arm == "unconfirmed_terminal" {
				physical.failErr = errors.New("Fail acknowledgment unavailable")
			}
			store := &eventRetentionStore{trace: &trace}
			legacy := NewLegacyEventSink(binding, LegacyEventPorts{Source: physical, Provisioner: provider, Checkpoints: store})
			var sink EventSink = legacy
			if arm == "disposition_refused" {
				sink = &eventRetentionRefusal{EventSink: legacy}
			}
			session, err := NewRunEventSession(binding, sink, 1)
			if err != nil {
				t.Fatal(err)
			}
			ctx = WithRunEventSession(ctx, session)
			source := NewSinkTaskSource(session, physical)
			projected := NewSinkProvisioner(session, provider)
			ws, err := provider.Provision(ctx, ProvisionOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if err := source.Progress(ctx, binding.Lease.Token, 10, "working"); err == nil {
				t.Fatal("fixture progress failure not recorded")
			}
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: TaskLease{Run: binding.Run, TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation}, Source: source, Provisioner: projected, Checkpoints: NewSinkCheckpointStore(session, store)})
			f.SetWorkspace(ws)
			request := Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: "progress refused"}, AcceptedResult: &HandledRunError{Reason: "progress refused"}, CleanupErrorsFatal: true}
			request.InspectionRequired = arm == "ordinary_positive"
			prepared, err := f.Prepare(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if arm == "ordinary_positive" {
				if err := projected.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(prepared, ws, WorktreeInspectionOnly); err == nil || len(trace) != 0 {
					t.Fatal("inspection admitted before Fail confirmation")
				}
			}
			if arm == "pre_confirmation" || arm == "lost_authority" {
				if arm == "lost_authority" {
					owner.ObserveLoss(&LeaseLostError{Loss: LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: LeaseLossOwnerMismatch}}, false)
				}
				if err := projected.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(prepared, ws, WorktreeCleanupReady); err == nil || len(trace) != 0 {
					t.Fatal("unconfirmed or lost authority admitted cleanup-ready")
				}
				return
			}
			callctx := prepared
			if arm == "confirmed_fail_origin" {
				callctx = ctx
			}
			result := f.Finalize(callctx, request)
			// Exercise the barrier with a live detached context, rather than
			// accidentally passing a negative because delivery canceled it.
			prepared = context.WithoutCancel(prepared)
			if arm == "unconfirmed_terminal" {
				before := len(trace)
				if owner.CanCleanup() || projected.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(prepared, ws, WorktreeCleanupReady) == nil || len(trace) != before {
					t.Fatal("unconfirmed terminal admitted cleanup-ready")
				}
				return
			}
			if arm == "disposition_refused" {
				if !owner.CanCleanup() {
					t.Fatal("disposition error changed confirmed Fail")
				}
				if _, err := os.Stat(root); err != nil || provider.ready {
					t.Fatal("refused required disposition authorized cleanup")
				}
				return
			}
			if !owner.CanCleanup() {
				t.Fatalf("Fail not confirmed: %v", result)
			}
			if arm == "ordinary_positive" {
				want := []string{"fail", "clear", "disposition:" + WorktreeInspectionOnly}
				if _, err := os.Stat(root); err != nil || !reflect.DeepEqual(trace, want) {
					t.Fatalf("inspection retention: trace=%v stat=%v result=%v", trace, err, result)
				}
				return
			}
			if arm == "without_frozen_context" {
				for _, value := range []string{WorktreeCleanupReady, WorktreeInspectionOnly} {
					before := len(trace)
					if projected.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, value) == nil || len(trace) != before {
						t.Fatalf("%s admitted without prepared Fail", value)
					}
				}
				return
			}
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("confirmed Fail and clearance did not admit cleanup-ready retention: root_exists=%t trace=%v result=%v", err == nil, trace, result)
			}
			want := []string{"fail", "clear", "disposition:" + WorktreeCleanupReady, "cleanup"}
			if !reflect.DeepEqual(trace, want) {
				t.Fatalf("retention order=%v want=%v", trace, want)
			}
			for _, kind := range []string{"progress", "state_ack", "gate_evaluation", "checkpoint_save", "terminal_outcome"} {
				if _, err := session.Deliver(prepared, RunEvent{Kind: kind, Payload: []byte(`{"forbidden":true}`)}); err == nil {
					t.Fatalf("post-failure workflow reporting admitted %s", kind)
				}
			}
		})
	}
}

type eventRetentionRefusal struct{ EventSink }

func (s *eventRetentionRefusal) Deliver(ctx context.Context, event RunEvent) (EventReceipt, error) {
	if event.Kind == "workspace_disposition" {
		return EventReceipt{}, errors.New("disposition refused")
	}
	return s.EventSink.Deliver(ctx, event)
}
