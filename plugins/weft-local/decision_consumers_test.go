package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func nativeConsumerPlugin(t *testing.T) (*Plugin, *sqlite.DecisionContextStore, *model.Task, *escalation.Escalation) {
	t.Helper()
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "owner.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	native := s.DecisionContextStore()
	s.DB().SetMaxOpenConns(1)
	if _, err = s.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
		t.Fatal(err)
	}
	p, err := New("", WithProjectRoot(root), WithNativeDecisionStore(native))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	project, err := p.services.entity.Projects.Create(t.Context(), model.CreateProject{Name: "decision consumers"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.services.entity.Tasks.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "waiting for decision"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = p.services.entity.Tasks.TransitionTask(t.Context(), task.ID, service.TaskTransitionCommand{Status: model.TaskStatusEscalated, Force: true, ChangedBy: "operator", Reason: "decision required"})
	if err != nil {
		t.Fatal(err)
	}
	e, err := native.InsertEscalation(t.Context(), &escalation.Escalation{ID: "consumer-question", TaskID: task.ID, Question: "Proceed?", Options: []string{"yes", "no"}, Metadata: map[string]string{"model": "fixture"}, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ExecutorName: "fixture", ContextSummary: "context", WorktreePath: filepath.Join(root, "inspection")})
	if err != nil {
		t.Fatal(err)
	}
	return p, native, task, e
}

func TestNativeDecisionPublicTools(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unclaimed", true: "claimed"}[claimed], func(t *testing.T) {
			p, native, task, e := nativeConsumerPlugin(t)
			contract, err := native.DispatchAcceptanceContract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			params := daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, RepoRoot: p.projectRoot, EntityRef: task.ID}
			if claimed {
				c, err := native.Context(t.Context(), params)
				if err != nil {
					t.Fatal(err)
				}
				_, err = native.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, ExpectedProviderNamespace: c.ProviderNamespace, PreparationID: "consumer-preparation", Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: c.RepoRoot, AgentID: "fixture", ExecutionSource: "redispatch", Metadata: map[string]string{"settlement_contract": daemonproto.DispatchSettlementContract, "escalation_id": e.ID, "escalation_revision": c.Decisions[0].Revision, daemonproto.OutsideDecisionContextRevision: c.ContextRevision}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			before, err := native.GetTask(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range []string{"first", "replacement"} {
				_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "escalation_id": e.ID, "answer": answer}))
				if claimed {
					if err == nil {
						t.Fatal("manual resolve bypassed claim")
					}
				} else if answer == "replacement" {
					if decisionCode(err) != "CONFLICT/decision_answer_conflict" {
						t.Fatalf("replacement: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			after, err := native.GetTask(t.Context(), task.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("manual resolution changed task", err)
			}
			saved, err := native.GetEscalation(t.Context(), e.ID)
			if err != nil {
				t.Fatal(err)
			}
			if claimed {
				if !reflect.DeepEqual(e, saved) {
					t.Fatal("claim refusal wrote answer")
				}
			} else if saved.Answer != "first" || saved.ResolvedBy != "operator" || saved.ResolvedAt == nil {
				t.Fatal("answer overwrite changed", saved)
			}
			c, err := native.Context(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			if !claimed && c.RedispatchEligible {
				t.Fatal("resolved decision redispatch eligible")
			}
			daemon := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{EscalationProvider: native})
			var req gomcp.CallToolRequest
			req.Params.Arguments = map[string]any{"action": "list_escalations"}
			result, err := daemon.Handle(t.Context(), req)
			if err != nil || result.IsError {
				t.Fatal("owner observation failed", result, err)
			}
			counter := daemon.EscalationHintCounter()
			if counter == nil {
				t.Fatal("native count not available for hints")
			}
			count, err := counter.CountPendingEscalations(t.Context())
			if err != nil || count != map[bool]int{true: 1, false: 0}[claimed] {
				t.Fatal(count, err)
			}
			if _, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list_escalations"})); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type consumerPublisher struct {
	events []escalation.ResolutionEvent
	fail   bool
}

func (p *consumerPublisher) PublishResolution(_ context.Context, e escalation.ResolutionEvent) error {
	p.events = append(p.events, e)
	if p.fail {
		return errors.New("publication unavailable")
	}
	return nil
}
func TestNativeDecisionSharedResolver(t *testing.T) {
	for _, mode := range []string{"reopen", "publish-failure", "missing-task", "taskless", "claimed"} {
		t.Run(mode, func(t *testing.T) {
			p, native, task, e := nativeConsumerPlugin(t)
			pub := &consumerPublisher{fail: mode == "publish-failure"}
			if mode == "missing-task" || mode == "taskless" {
				orphan := *e
				orphan.ID = "orphan-question"
				orphan.TaskID = "missing-task"
				if mode == "taskless" {
					orphan.TaskID = ""
				}
				var err error
				e, err = native.InsertEscalation(t.Context(), &orphan)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "claimed" {
				c, err := native.DispatchAcceptanceContract(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				snapshot, err := native.Context(t.Context(), daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: c.ProviderNamespace, RepoRoot: p.projectRoot, EntityRef: task.ID})
				if err != nil {
					t.Fatal(err)
				}
				_, err = native.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, ExpectedProviderNamespace: c.ProviderNamespace, PreparationID: "shared-preparation", Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: p.projectRoot, AgentID: "fixture", ExecutionSource: "redispatch", Metadata: map[string]string{"settlement_contract": daemonproto.DispatchSettlementContract, "escalation_id": e.ID, "escalation_revision": snapshot.Decisions[0].Revision, daemonproto.OutsideDecisionContextRevision: snapshot.ContextRevision}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			h := sharedtasks.New(sharedtasks.LocalDeps{TaskStore: native, LifecycleStore: native, StatusLogStore: native, WorkLogStore: native, EscalationStore: native, ResolutionPublisher: pub, ImplementationEntryCheck: func(context.Context, *model.Task) error { return nil }})
			for _, answer := range []string{"first", "replacement"} {
				result, err := h.ResolveEscalation(t.Context(), e.ID, answer, shared.Actor{AgentID: "operator"})
				if mode == "claimed" {
					if !errors.Is(err, shared.ErrConflict) || len(pub.events) != 0 {
						t.Fatal("shared resolver omitted typed claim refusal", err)
					}
					continue
				}
				if err != nil || result.Resolution.Answer != answer {
					t.Fatal(result, err)
				}
				switch mode {
				case "missing-task":
					if result.ReopenError == nil || len(pub.events) != 0 {
						t.Fatal("missing task lost partial result", result)
					}
				case "taskless":
					if result.Task != nil || result.ReopenError != nil {
						t.Fatal("taskless resolution changed", result)
					}
				default:
					if result.Task == nil || result.Task.Status != shared.StatusInProgress || result.Task.ClaimedBy != "operator" || result.Task.AssignedTo != "operator" {
						t.Fatal("shared reopen changed", result)
					}
					// The shared pipeline suppresses the existing unsupported work-log
					// capability. Publication failure also leaves reopen successful.
					if result.ReopenError != nil {
						t.Fatal("successful reopen changed", result.ReopenError)
					}
				}
			}
			if mode == "reopen" || mode == "publish-failure" || mode == "taskless" {
				if len(pub.events) != 2 || pub.events[1].Answer != "replacement" {
					t.Fatal("publication/overwrite semantics changed", pub.events)
				}
			}
		})
	}
}

func TestNativeDecisionInterchange(t *testing.T) {
	p, native, _, _ := nativeConsumerPlugin(t)
	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{SourceID: "import-project", Name: "import project"})
	env.Tasks = append(env.Tasks, syncinterchange.Task{SourceID: "import-task", ProjectSourceID: "import-project", Title: "import task", Priority: "high"})
	env.Escalations = append(env.Escalations, syncinterchange.Escalation{SourceID: "import-question", TaskSourceID: "import-task", Question: "Imported?", Options: []string{"yes"}, Metadata: map[string]string{"source": "fixture"}, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Answer: "yes", ResolvedBy: "importer", ExecutorName: "fixture", ContextSummary: "context", WorktreePath: "inspection"})
	at := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC)
	env.Escalations[0].ResolvedAt = &at
	file := writeImportEnvelopeFileForTxnTest(t, env)
	for range 2 {
		if _, err := p.HandleRequest(t.Context(), "import", mustMarshal(t, map[string]any{"action": "import", "file": file})); err != nil {
			t.Fatal(err)
		}
	}
	e, err := native.GetEscalation(t.Context(), "import-question")
	if err != nil {
		t.Fatal(err)
	}
	wire := env.Escalations[0]
	if e.ID != wire.SourceID || e.TaskID == wire.TaskSourceID || e.Question != wire.Question || !reflect.DeepEqual(e.Options, wire.Options) || !reflect.DeepEqual(e.Metadata, wire.Metadata) || !e.CreatedAt.Equal(wire.CreatedAt) || !e.ResolvedAt.Equal(*wire.ResolvedAt) || e.Answer != wire.Answer || e.ResolvedBy != wire.ResolvedBy || e.ExecutorName != wire.ExecutorName || e.ContextSummary != wire.ContextSummary || e.WorktreePath != wire.WorktreePath {
		t.Fatal("import changed fields", e)
	}
	if _, err = p.HandleRequest(t.Context(), "export", mustMarshal(t, map[string]any{"action": "export", "output": filepath.Join(t.TempDir(), "export.json")})); err != nil {
		t.Fatal(err)
	}
	// A duplicate imported identity fails after task creation; the provider
	// transaction must roll back all entities and the ledger, not just the question.
	env.Projects[0].Name = "conflicting import"
	env.Tasks[0].Title = "rollback task"
	file = writeImportEnvelopeFileForTxnTest(t, env)
	if _, err = p.HandleRequest(t.Context(), "import", mustMarshal(t, map[string]any{"action": "import", "file": file})); err == nil {
		t.Fatal("duplicate identity imported")
	}
	tasks, err := native.ListTasks(t.Context(), storage.TaskFilter{})
	if err != nil || len(tasks) != 2 {
		t.Fatal("failed import left task rows", len(tasks), err)
	}
	rollback := importTxnFailureEnvelope(true)
	_, err = p.HandleRequest(t.Context(), "import", mustMarshal(t, map[string]any{"action": "import", "file": writeImportEnvelopeFileForTxnTest(t, rollback)}))
	requireRolledBackImportError(t, err, 3)
	if _, err = native.GetEscalation(t.Context(), "esc-rollback"); !errors.Is(err, escalation.ErrNotFound) {
		t.Fatal("decision survived failed provider import", err)
	}
	tasks, err = native.ListTasks(t.Context(), storage.TaskFilter{})
	if err != nil || len(tasks) != 2 {
		t.Fatal("post-decision failure left task rows", len(tasks), err)
	}
	digest, err := interchangeEnvelopeDigest(env)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := native.GetInterchangeImport(t.Context(), digest)
	if err != nil || ledger != nil {
		t.Fatal("failed import committed ledger", ledger, err)
	}
}

func TestNativeDecisionCompositionRefusesMixedOwners(t *testing.T) {
	_, native, _, _ := nativeConsumerPlugin(t)
	for _, options := range [][]Option{
		{WithStore(native)},
		{WithNativeDecisionStore(native), WithEscalationStore(nil)},
		{WithNativeDecisionStore(native), WithStore(native.SQLiteStore)},
	} {
		p, err := New("", options...)
		if err == nil {
			_ = p.Close()
			t.Fatal("native owner accepted mixed consumer composition")
		}
	}
}

// Reuse the current host protocol observer against native settlement reads.
// Both sides use public strict decoders; no compatibility SQL view is involved.
func TestNativeDecisionProtocolObservers(t *testing.T) {
	p, native, task, e := nativeConsumerPlugin(t)
	settlement := native.SettlementBackend()
	lifecycle := p.services.entity.Tasks.NewDispatchLifecycleBackend(native)
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		var out any
		var err error
		if method == daemonproto.MethodDispatchLifecycleContract {
			if _, err = daemonproto.DecodeDispatchLifecycleRequest(method, raw); err != nil {
				return nil, err
			}
			out, err = lifecycle.Contract(ctx)
		} else {
			request, decodeErr := daemonproto.DecodeDispatchSettlementRequest(method, raw)
			if decodeErr != nil {
				return nil, decodeErr
			}
			switch request := request.(type) {
			case daemonproto.DispatchLifecycleContractParams:
				out, err = settlement.Contract(ctx)
			case daemonproto.DispatchSettlementPendingParams:
				out, err = settlement.ListPending(ctx, request)
			default:
				return nil, errors.New("unexpected observer request")
			}
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	provider := mcp.NewProtocolEscalationProvider(invoke, p.projectRoot)
	rows, err := provider.PendingForTask(t.Context(), task.ID)
	if err != nil || len(rows) != 1 || rows[0].Escalation.ID != e.ID || rows[0].Revision == "" {
		t.Fatal("native pending context unavailable", rows, err)
	}
	count, err := provider.CountPendingEscalations(t.Context())
	if err != nil || count != 1 {
		t.Fatal("native protocol hint", count, err)
	}
	_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "escalation_id": e.ID, "answer": "yes"}))
	if err != nil {
		t.Fatal(err)
	}
	rows, err = provider.PendingForTask(t.Context(), task.ID)
	if err != nil || len(rows) != 0 {
		t.Fatal("resolved native decision exposed as pending", rows, err)
	}
	count, err = provider.CountPendingEscalations(t.Context())
	if err != nil || count != 0 {
		t.Fatal("stale protocol hint", count, err)
	}
}
