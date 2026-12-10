package sharedtasks_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// cloudDesignCompletionModel models the documented cloud policy; it does not
// import or verify the real cloud implementation. Cross-repo verification is
// owed in the hosted provider whenever this contract changes.
type cloudDesignCompletionModel struct {
	approved bool
	calls    int
	force    bool
	taskID   string
	err      error
}

func (p *cloudDesignCompletionModel) CheckTaskProvenance(_ context.Context, task *shared.Task, forceBypass bool) (shared.ProvenanceResult, error) {
	p.calls++
	p.force = forceBypass
	p.taskID = task.ID
	return shared.ProvenanceResult{OK: p.approved || forceBypass, Reason: "approved design required"}, p.err
}

var _ shared.CompletionProvenancePolicy = (*cloudDesignCompletionModel)(nil)

// The reverse assertion catches removal of the method too: an implementation
// assertion alone would continue compiling if the interface became empty.
type pinnedCompletionProvenance interface {
	CheckTaskProvenance(context.Context, *shared.Task, bool) (shared.ProvenanceResult, error)
}

var _ pinnedCompletionProvenance = (shared.CompletionProvenancePolicy)(nil)

type completionAuditRow struct {
	taskID     string
	from, to   shared.Status
	by, reason string
}
type completionAuditRecorder struct{ rows []completionAuditRow }

var _ shared.AuditSink = (*completionAuditRecorder)(nil)

func (a *completionAuditRecorder) RecordStatus(_ context.Context, id string, from, to shared.Status, by, reason string) error {
	a.rows = append(a.rows, completionAuditRow{id, from, to, by, reason})
	return nil
}
func (*completionAuditRecorder) RecordWork(context.Context, string, string, string, string) error {
	return nil
}
func (a *completionAuditRecorder) assert(t *testing.T, want ...completionAuditRow) {
	t.Helper()
	if len(a.rows) != len(want) {
		t.Fatalf("RecordStatus count = %d, want %d; rows=%+v", len(a.rows), len(want), a.rows)
	}
	if len(want) > 0 && !reflect.DeepEqual(a.rows, want) {
		t.Fatalf("audit rows = %+v, want %+v", a.rows, want)
	}
}

// Bridge the production local StatusLogStore port to the same recording
// AuditSink fake, so duplicate service-side and handler-side writes both count.
type completionStatusBridge struct {
	storage.StatusLogStore
	sink *completionAuditRecorder
}

func (b completionStatusBridge) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	err := b.sink.RecordStatus(ctx, p.TaskID, shared.Status(p.FromStatus), shared.Status(p.ToStatus), p.ChangedBy, p.Reason)
	return &model.StatusTransition{}, err
}

func TestCompletionContract_CloudModel(t *testing.T) {
	for _, mode := range []string{"refused", "approved", "bypass", "error", "unauthorized"} {
		t.Run(mode, func(t *testing.T) {
			svc, store := newTestServiceForAdapter(t)
			task := seedClaimableTask(t, svc, store)
			h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
			p := &cloudDesignCompletionModel{approved: mode == "approved"}
			if mode == "error" {
				p.err = errors.New("evidence unavailable")
			}
			h.Provenance = p
			a := &completionAuditRecorder{}
			h.Audit = a
			ctx := context.Background()
			_, err := h.Claim(ctx, task.ID, shared.Actor{AgentID: "owner"})
			if err != nil {
				t.Fatal(err)
			}
			if p.calls != 0 {
				t.Fatalf("completion policy ran during Claim: %d calls", p.calls)
			}
			enterAdapterCheckedWork(t, svc, task.ID)
			before, err := h.Store.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			a.rows = nil
			actor := shared.Actor{AgentID: "owner"}
			if mode == "unauthorized" {
				actor.AgentID = "stranger"
			}
			var opts []shared.CompleteOption
			if mode == "bypass" {
				opts = append(opts, shared.WithCompletionBypass(shared.CompletionBypass{Force: true, Operator: "operator", Reason: "test intent"}))
			}
			result, err := h.Complete(ctx, task.ID, "done", actor, opts...)
			wantCalls := 1
			if mode == "unauthorized" {
				wantCalls = 0
			}
			if p.calls != wantCalls {
				t.Fatalf("CheckTaskProvenance calls = %d, want %d", p.calls, wantCalls)
			}
			if wantCalls == 1 && (p.taskID != task.ID || p.force != (mode == "bypass")) {
				t.Fatalf("policy inputs = %+v", p)
			}
			allowed := mode == "approved" || mode == "bypass"
			if allowed {
				if err != nil {
					t.Fatalf("admitted completion: %v", err)
				}
				if result.Task.Status != shared.StatusCompleted {
					t.Fatalf("status = %s", result.Task.Status)
				}
				a.assert(t) // No separate status write after the atomic lifecycle operation.
				assertCompletionHistory(t, store, task.ID, "owner", "done")
				if _, err := h.Complete(ctx, task.ID, "again", actor, opts...); !errors.Is(err, shared.ErrInvalid) {
					t.Fatalf("repeat completion = %v", err)
				}
				a.assert(t) // No separate status write after the atomic lifecycle operation.
				assertCompletionHistory(t, store, task.ID, "owner", "done")
			} else {
				wantErr := shared.ErrInvalid
				if mode == "error" {
					wantErr = p.err
				}
				if mode == "unauthorized" {
					wantErr = shared.ErrForbidden
				}
				if !errors.Is(err, wantErr) {
					t.Fatalf("refused completion = %v, want %v", err, wantErr)
				}
				a.assert(t)
				after, getErr := h.Store.GetTask(ctx, task.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				if !reflect.DeepEqual(after, before) {
					t.Fatalf("refused completion mutated task: before=%+v after=%+v", before, after)
				}
			}
		})
	}
}

type completionPrerequisites struct {
	policy *pluginservice.SDLCPrerequisitePolicy
	calls  int
	deny   bool
}

func (p *completionPrerequisites) CheckPrerequisites(ctx context.Context, task *model.Task, force bool) (serviceapi.PrerequisiteResult, error) {
	p.calls++
	if p.deny {
		return serviceapi.PrerequisiteResult{Reason: "primer unavailable"}, nil
	}
	return p.policy.CheckPrerequisites(ctx, task, force)
}

func TestCompletionContract_LocalClaimGatingAndAudit(t *testing.T) {
	base, store := newTestServiceForAdapter(t)
	designTask := seedNeedsDesignTask(t, base, store)
	p := &completionPrerequisites{policy: pluginservice.NewSDLCPrerequisitePolicy()}
	deps := pluginservice.DepsFromFullStore(store)
	a := &completionAuditRecorder{}
	deps.Audit.StatusLog = completionStatusBridge{StatusLogStore: store, sink: a}
	svc := pluginservice.NewTaskService(deps, pluginservice.WithPrerequisitePolicy(p), pluginservice.WithCompletionDefinitions(pluginservice.NewWorkflowProcessDefinitionLookup(store, "")))
	ctx := context.Background()
	if _, err := svc.Claim(ctx, designTask.ID, "owner"); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("local design claim = %v, want ErrInvalid", err)
	}
	if p.calls != 1 {
		t.Fatalf("claim prerequisite calls = %d, want 1", p.calls)
	}
	a.assert(t)
	task := seedClaimableTask(t, base, store)
	claimed, err := svc.Claim(ctx, task.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if p.calls != 2 {
		t.Fatalf("allowed claim prerequisite calls = %d, want 2", p.calls)
	}
	// Evidence becoming unavailable after claim must NOT introduce a local
	// completion gate. The cloud model above independently gates completion.
	enterAdapterCheckedWork(t, svc, task.ID)
	p.deny = true
	a.rows = nil
	completed, err := svc.Complete(ctx, task.ID, "owner", "done")
	if err != nil {
		t.Fatalf("local completion re-gated: %v", err)
	}
	if p.calls != 2 {
		t.Fatalf("local Complete invoked claim policy: calls=%d", p.calls)
	}
	if completed.Status != model.TaskStatusCompleted || completed.AssignedTo != claimed.AssignedTo {
		t.Fatalf("completed task = %+v", completed)
	}
	a.assert(t) // No separate status write after the atomic lifecycle operation.
	assertCompletionHistory(t, store, task.ID, "owner", "done")
	if _, err := svc.Complete(ctx, task.ID, "owner", "again"); err != nil {
		t.Fatalf("repeat Complete = %v", err)
	}
	a.assert(t) // No separate status write after the atomic lifecycle operation.
	assertCompletionHistory(t, store, task.ID, "owner", "done")
}

// The former recorder-only assertion encoded the separate-write defect. Read
// real persisted completion rows so transaction writes and duplicates are visible.
func assertCompletionHistory(t *testing.T, store storage.StatusLogStore, id, actor, summary string) {
	t.Helper()
	rows, err := store.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	var completed []model.StatusTransition
	for _, row := range rows {
		if row.ToStatus == string(model.TaskStatusCompleted) {
			completed = append(completed, row)
		}
	}
	if len(completed) != 1 || completed[0].FromStatus != string(model.TaskStatusInProgress) || completed[0].ChangedBy != actor || completed[0].Reason != summary {
		t.Fatalf("persisted completion history = %+v", completed)
	}
}
