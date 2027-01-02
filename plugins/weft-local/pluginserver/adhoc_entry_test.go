//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

type approvedProof struct{ content, revision, attestation string }

func readApprovedProof(t *testing.T, f *coordFixture) approvedProof {
	t.Helper()
	d, err := f.store.GetDesignByTaskID(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	a, err := designapproval.ResolveDesign(t.Context(), designapproval.PortsFromStore(f.store), d)
	if err != nil || !a.ApprovalValid || a.Attestation == nil || d.Content == "" {
		t.Fatalf("approval missing: %+v %v", a, err)
	}
	return approvedProof{d.Content, serviceRevision(d), a.Attestation.ID}
}

type refusingAdhocEntry struct{ revision string }

func (r refusingAdhocEntry) ResolveWorkflowStartState(_ context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	if !req.FreshAdhoc || req.Status == nil {
		return dispatch.WorkflowStartStateAnswer{}, errors.New("missing fresh entry request")
	}
	return dispatch.WorkflowStartStateAnswer{}, daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowEntryDeclinedError{
		EntryState: *req.Status, WorkingEntryState: "todo", ApprovedRevision: r.revision,
	})
}

func assertEntryDeclined(t *testing.T, f *coordFixture, deps dispatch.Deps, input dispatch.DispatchInput, revision string) {
	t.Helper()
	ctx := t.Context()
	before, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	filter := storage.StatusLogFilter{TaskID: f.task}
	history, err := f.store.ListStatusTransitions(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	working := "needs_design"
	if revision != "" {
		working = "todo"
		deps.WorkflowStartStateResolver = refusingAdhocEntry{revision}
	}
	adhoc := *deps.Adhoc
	deps.Adhoc = &adhoc
	call := deps.Adhoc.TaskCall
	reserves := 0
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocReserve {
			reserves++
		}
		return call(ctx, method, p)
	}
	out, err := dispatch.NewService(deps).Dispatch(ctx, input)
	d := dispatch.DiagnoseAdhoc(out, err)
	after, e := f.store.GetTask(ctx, f.task)
	if e != nil || reserves != 0 || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) || f.count(t, "adhoc_task_guards") != 0 {
		t.Fatalf("entry affected task: reserves=%d err=%v read=%v", reserves, err, e)
	}
	rows, e := f.store.ListStatusTransitions(ctx, filter)
	if e != nil || !reflect.DeepEqual(history, rows) {
		t.Fatalf("history changed: %v", e)
	}
	var declined *daemonproto.WorkflowEntryDeclinedError
	if !errors.As(err, &declined) || declined.ApprovedRevision != revision || d == nil || d.Details["entry_state"] != string(before.Status) || !strings.Contains(d.NextStep, working) || !strings.Contains(d.Message, revision) {
		t.Fatalf("missing alternative: %v %+v", err, d)
	}
}

func assertApprovedEntryDecline(t *testing.T, f *coordFixture, revision, workflow string) {
	t.Helper()
	def, err := process.ParseProcessYAML([]byte(workflow))
	if err != nil {
		t.Fatal(err)
	}
	task := &model.Task{ID: f.task, Status: model.TaskStatusDesignReady}
	_, err = service.AdhocWorkflowEntry(t.Context(), f.store, task, def, string(task.Status))
	var decline *daemonproto.WorkflowEntryDeclinedError
	if !errors.As(err, &decline) || decline.ApprovedRevision != revision || decline.WorkingEntryState != "todo" {
		t.Fatalf("approved decline: %v", err)
	}
}

type designFlagOnly struct{ *sqlite.SQLiteStore }

func (s designFlagOnly) GetDesignByTaskID(_ context.Context, id string) (*model.Design, error) {
	return &model.Design{ID: "draft", TaskID: id, Content: "unverified", Status: string(model.DesignStatusApproved)}, nil
}

func TestAdhocEntryRequiresApprovalEvidence(t *testing.T) {
	f := newCoordFixture(t)
	def, err := process.ParseProcessYAML(sdlccontract.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	task := &model.Task{ID: f.task, Status: model.TaskStatusTodo}
	if start, err := service.AdhocWorkflowEntry(t.Context(), f.store, task, def, string(task.Status)); err != nil || start != "todo" {
		t.Fatalf("ordinary entry %q: %v", start, err)
	}
	task.Status = model.TaskStatusNeedsDesign
	if start, err := service.AdhocWorkflowEntry(t.Context(), designFlagOnly{f.store}, task, def, string(task.Status)); err == nil || start != "" {
		t.Fatalf("bare approval admitted %q", start)
	}
}

func TestAdhocEntryInitialDesign(t *testing.T) {
	const workflow = `process: {name: coordination-fixture}
initial: needs_design
states:
 - name: needs_design
   executor_action: design
   execution: {session_affinity: needs_design}
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - name: implement_design
   executor_action: implement
   execution: {session_affinity: needs_design}
 - {name: verified, terminal: true, terminal_kind: success}
transitions:
 - {from: needs_design, to: [implement_design]}
 - {from: implement_design, to: [verified]}
`
	for _, tc := range []struct {
		name     string
		approved bool
	}{{"missing", false}, {"approved", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newCoordFixtureWithProcess(t, workflow)
			if tc.approved {
				tasks := service.NewTaskService(service.DepsFromFullStore(f.store))
				if _, err := tasks.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true}); err != nil {
					t.Fatal(err)
				}
				seedBridgeDesignApproval(t, f.store, tasks, f.task, "author", model.DesignApprovalAttestation)
				if _, err := tasks.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Force: true}); err != nil {
					t.Fatal(err)
				}
				readApprovedProof(t, f)
			}
			backend, err := newDaemonDispatchMCPBackend(f.plugin)
			if err != nil {
				t.Fatal(err)
			}
			status := string(model.TaskStatusTodo)
			answer, err := (adhocReadPorts{backend}).ResolveWorkflowStartState(ctx, dispatch.WorkflowStartStateRequest{TaskID: f.task, Status: &status, FreshAdhoc: true})
			if tc.approved {
				var decline *transport.ProtocolError
				if !errors.As(err, &decline) || decline.Code != daemonproto.CodeWorkflowStartDeclined || decline.Details[daemonproto.DeclineReasonDetailKey] != daemonproto.DeclineReasonNoReachableEntry {
					t.Fatalf("expected refusal without a fresh implementation route, got %+v, %v", answer, err)
				}
				return
			}
			if err != nil || answer.StartState != "needs_design" || answer.Source != daemonproto.WorkflowStartSourceInitial {
				t.Fatalf("expected initial design entry, got %+v, %v", answer, err)
			}
		})
	}
}

func TestAdhocReviewResumeNoStoredDesign(t *testing.T) {
	ctx := t.Context()
	f := newCoordFixture(t)
	installDesignWorkflow(t, f, string(sdlccontract.MustRead("software-engineering")))
	backend, err := newDaemonDispatchMCPBackend(f.plugin)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []model.TaskStatus{model.TaskStatusTodo, model.TaskStatusNeedsDesign} {
		if status == model.TaskStatusNeedsDesign {
			if _, err := newArtifactTaskService(f.store, f.root).TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: status, Force: true}); err != nil {
				t.Fatal(err)
			}
		}
		raw := string(status)
		got, err := (adhocReadPorts{backend}).ResolveWorkflowStartState(ctx, dispatch.WorkflowStartStateRequest{TaskID: f.task, Status: &raw, FreshAdhoc: true, AllowRecovery: true})
		if err != nil || !got.RecoveryEnabled || got.Recovery != nil || got.StartState != raw {
			t.Errorf("status %s got %+v: %v", status, got, err)
		}
	}
}
