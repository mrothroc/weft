//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type startReadStore struct {
	storage.Store
	projects int
}

func (s *startReadStore) GetTask(context.Context, string) (*model.Task, error) {
	return &model.Task{ID: "task", ProjectID: "project"}, nil
}

func (s *startReadStore) GetProject(context.Context, string) (*model.Project, error) {
	s.projects++
	if s.projects == 1 {
		return nil, errors.New("private store failure")
	}
	return &model.Project{ProcessName: "simple-pipeline"}, nil
}

type startReadRecorder struct {
	adhocReadPorts
	calls int
	first error
}

func (r *startReadRecorder) ResolveWorkflowStartState(ctx context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	r.calls++
	answer, err := r.adhocReadPorts.ResolveWorkflowStartState(ctx, req)
	if r.calls == 1 {
		r.first = err
	}
	return answer, err
}

func TestWorkflowStartStateTransientLookupRetries(t *testing.T) {
	store := &startReadStore{}
	backend := &daemonDispatchMCPBackend{
		store:              store,
		taskSvc:            service.NewTaskService(service.DepsFromFullStore(store)),
		processDefinitions: service.NewWorkflowProcessDefinitionLookup(store, t.TempDir()),
	}
	resolver := &startReadRecorder{adhocReadPorts: adhocReadPorts{backend}}
	host := dispatch.NewService(dispatch.Deps{WorkflowStartStateResolver: resolver})
	spec := &dispatch.WorkflowEnqueueSpec{StartState: "pending"}
	err := host.ApplyPluginStartState(t.Context(), spec, "simple-pipeline", "task", "processing", nil)
	var pe *transport.ProtocolError
	if !errors.As(resolver.first, &pe) || pe.Code != daemonproto.CodeWorkflowStartUnavailable ||
		pe.Details[daemonproto.ErrorKindDetailKey] != daemonproto.ErrorKindWorkflowStartUnavailable ||
		pe.Details[daemonproto.DeclineReasonDetailKey] != nil || strings.Contains(pe.Message, "private") {
		t.Errorf("want unavailable without private details, got %#v", resolver.first)
	}
	if err != nil || resolver.calls != 2 || store.projects != 2 || spec.StartState != "processing" {
		t.Fatalf("calls=%d reads=%d state=%s err=%v", resolver.calls, store.projects, spec.StartState, err)
	}
}

func TestWorkflowStartStateDefinitionFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		kind  string
	}{
		{"temporary file", &coreprocess.ProjectWorkflowFileError{Err: syscall.EIO}, daemonproto.ErrorKindWorkflowStartUnavailable},
		{"invalid file", &coreprocess.ProjectWorkflowFileError{Err: errors.New("timeout is invalid")}, daemonproto.ErrorKindWorkflowStartDeclined},
		{"inaccessible file", &coreprocess.ProjectWorkflowFileError{Err: syscall.EACCES}, daemonproto.ErrorKindWorkflowStartDeclined},
		{"dependency deadline", context.DeadlineExceeded, daemonproto.ErrorKindWorkflowStartUnavailable},
		{"empty", nil, daemonproto.ErrorKindWorkflowStartDeclined},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := workflowStartDefinitionFailure(t.Context(), "task", "process", tc.cause)
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) ||
				pe.Details[daemonproto.ErrorKindDetailKey] != tc.kind {
				t.Fatalf("want %s, got %v", tc.kind, err)
			}
		})
	}
}

type failedSchedulerRead struct {
	storage.SchedulerDispatchStore
	storage.Store
	err error
}

func (s failedSchedulerRead) WithSchedulerPolicy(context.Context, daemonproto.SchedulerDispatchSelection, func() time.Time, func(storage.Store, *model.Task) error) error {
	return s.err
}

func TestWorkflowStartStateSchedulerReadProvenance(t *testing.T) {
	_, deps, selected := schedulerServiceFixture(t, nil)
	root := deps.ProjectRoot
	id := selected.Grant.Item.Key
	selection := daemonproto.SchedulerDispatchSelection{Origin: daemonproto.SchedulerDispatchOrigin{
		ProviderNamespace: selected.ProviderNamespace, RepoRoot: root, WorkKey: id,
		OccurrenceID: selected.OccurrenceID, AdmissionKey: selected.AdmissionKey,
	}, Source: selected.Grant.Acquisition}
	raw, err := json.Marshal(map[string]string{"task_id": id, "status": "claimed"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		cause error
		kind  string
	}{
		{"authority", model.ErrNotFound, ""},
		{"task", &storage.SchedulerTaskReadError{Err: model.ErrNotFound}, daemonproto.ErrorKindWorkflowStartTaskNotFound},
		{"outage", &storage.SchedulerTaskReadError{Err: errors.New("store down")}, daemonproto.ErrorKindWorkflowStartUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &daemonDispatchMCPBackend{root: root, store: failedSchedulerRead{err: tc.cause}}
			_, err := scopedPolicyTestCall(t.Context(), b, selection, daemonproto.MethodWorkflowStartState, raw)
			if tc.kind == "" {
				if !errors.Is(err, tc.cause) {
					t.Fatalf("lost authority error: %v", err)
				}
				return
			}
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) ||
				pe.Details[daemonproto.ErrorKindDetailKey] != tc.kind {
				t.Fatalf("want %s, got %v", tc.kind, err)
			}
		})
	}
}
