package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"log/slog"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type journalAppTransport struct {
	methods                      []string
	guardedParams                []hostproto.EnqueueParams
	provider                     *journalProtocolProvider
	store                        *journalProviderStore
	fault                        string
	calls, negotiations, reopens int
	receiptReads                 int
	lastLifecycleError           error
	lastEnqueueError             error
	requests                     []json.RawMessage
	hostRoot                     string
	durableIntentObserved        bool
	afterContract                func()
	afterLifecycleContract       bool
	malformedQueueInventory      bool
	afterQueueCommit             func()
	beforeQueueSend              func()
}

func (p *journalAppTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	p.methods = append(p.methods, req.Method)
	var result any = map[string]any{}
	switch req.Method {
	case hostproto.MethodRunContract:
		p.negotiations++
		raw, err := p.provider.HandleComponentRequest(ctx, "daemon", req.Method, req.Params)
		if err != nil {
			return nil, err
		}
		if p.calls > 0 && (p.fault == "unattested" || p.fault == "missing_flag") {
			var fields map[string]any
			if err = json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			delete(fields, "pool_admission_dedup")
			if p.fault != "missing_flag" {
				delete(fields, "dedup_namespace_id")
			}
			raw, err = json.Marshal(fields)
			if err != nil {
				return nil, err
			}
		}
		if p.afterContract != nil && p.afterLifecycleContract {
			p.afterLifecycleContract = false
			p.afterContract()
		}
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, nil
	case daemonproto.MethodDispatchLifecycleContract, daemonproto.MethodDispatchLifecycleOpen, daemonproto.MethodDispatchLifecycleRead, daemonproto.MethodDispatchLifecycleApply, daemonproto.MethodWorkSessionReserve, daemonproto.MethodWorkSessionRelease:
		if req.Method == daemonproto.MethodDispatchLifecycleApply {
			params, err := daemonproto.DecodeDispatchLifecycleApplyParams(req.Params)
			if err != nil {
				return nil, err
			}
			if params.Command.Kind == "reopen" {
				p.reopens++
			}
		}
		raw, err := p.provider.HandleComponentRequest(ctx, "daemon", req.Method, req.Params)
		if err != nil {
			p.lastLifecycleError = err
			return nil, err
		}
		if req.Method == daemonproto.MethodDispatchLifecycleApply && p.fault == "lost_reopen_ack" && p.reopens == 1 {
			command, e := daemonproto.DecodeDispatchLifecycleApplyParams(req.Params)
			if e != nil {
				return nil, e
			}
			if command.Command.Kind == "reopen" {
				return nil, context.DeadlineExceeded
			}
		}
		if req.Method == daemonproto.MethodDispatchLifecycleRead {
			snapshot, e := daemonproto.DecodeDispatchLifecycleReadResult(raw)
			if e != nil {
				return nil, e
			}
			for _, receipt := range snapshot.Receipts {
				if receipt.Kind == "acceptance" {
					p.receiptReads++
				}
			}
		}
		if req.Method == daemonproto.MethodDispatchLifecycleContract {
			p.afterLifecycleContract = p.afterContract != nil
		}
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, nil
	case hostproto.MethodEnqueue:
		p.calls++
		envelope, err := hostproto.DecodeGuardedEnqueueParams(req.Params)
		if err != nil {
			p.lastEnqueueError = err
			return nil, err
		}
		p.requests = append(p.requests, append([]byte(nil), envelope.Request...))
		p.guardedParams = append(p.guardedParams, envelope)
		db, e := sql.Open("sqlite", filepath.Join(p.hostRoot, ".weft", "daemon.db"))
		if e != nil {
			return nil, e
		}
		var namespace string
		var frozen []byte
		var intents int
		e = db.QueryRow("SELECT namespace,request,(SELECT count(*) FROM dispatch_enqueue_attempts WHERE run_id=s.run_id) FROM dispatch_enqueue_submissions s WHERE namespace_mode<>'' AND run_id=?", envelope.LifecycleBinding.RunID).Scan(&namespace, &frozen, &intents)
		_ = db.Close()
		if e != nil {
			return nil, e
		}
		p.durableIntentObserved = intents > 0 && string(frozen) == string(envelope.Request) && namespace == envelope.ExpectedDedupNamespaceID
		if !p.durableIntentObserved {
			return nil, errors.New("submission exposed before durable frozen intent")
		}

		if p.calls == 1 && p.fault == "before_send" {
			panic(journalCrashBeforeSend{})
		}
		if p.beforeQueueSend != nil {
			p.beforeQueueSend()
		}
		params := req.Params
		if p.malformedQueueInventory {
			// Inject an invalid inventory DTO before Send; the real provider
			// decoder returns an original-wire definite refusal.
			envelope.AvailableExecutors = nil
			params, err = json.Marshal(envelope)
			if err != nil {
				return nil, err
			}
		}
		raw, err := p.provider.HandleComponentRequest(ctx, "daemon", req.Method, params)
		if err != nil {
			p.lastEnqueueError = err
			return nil, err
		}
		if p.afterQueueCommit != nil {
			p.afterQueueCommit()
		}
		if p.calls == 1 && (p.fault == "lost_ack" || p.fault == "unattested" || p.fault == "missing_flag") {
			return nil, context.DeadlineExceeded
		}
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, nil
	case daemon.MethodTaskGet:
		result = map[string]any{"found": true, "task": map[string]any{"id": "task", "status": "paused"}}
	case daemon.MethodTaskDispatchConfig:
		result = map[string]any{"escalated_state": "paused"}
	case daemon.MethodTaskProjectProcessName:
		result = map[string]any{"process_name": "simple-pipeline"}
	case daemon.MethodHydrateTask:
		result = map[string]any{"quest": map[string]any{"task": map[string]any{"id": "task", "title": "payload"}}}
	case daemon.MethodPrerequisiteCheck:
		result = map[string]any{"may_begin": true}
	case daemon.MethodTaskReopenForRedispatch:
		return nil, errors.New("retired lifecycle method reached by Service")
	case hostproto.MethodWorkerLiveness:
		now := time.Now()
		result = hostproto.WorkerLivenessResult{Found: true, LastSeen: &now}
	case "workflow_start_state":
		result = map[string]any{"start_state": "pending", "source": "status", "process_name": "simple-pipeline"}
	case daemonproto.MethodWorkSessionBegin, daemonproto.MethodLocalPendingEscalations:
		raw, err := p.provider.HandleComponentRequest(ctx, "daemon", req.Method, req.Params)
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, err
	}
	raw, err := json.Marshal(result)
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, err
}
func (*journalAppTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*journalAppTransport) Close() error { return nil }

type journalProviderStore struct{ db *sql.DB }

func (s *journalProviderStore) DB() *sql.DB { return s.db }

type journalProtocolProvider struct {
	transport *plugin.StdioTransport
	sequence  atomic.Int64
}

func (p *journalProtocolProvider) HandleComponentRequest(ctx context.Context, component, method string, params json.RawMessage) (json.RawMessage, error) {
	response, err := p.transport.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: component, Method: method, Params: params, RequestID: fmt.Sprintf("journal-%d", p.sequence.Add(1))})
	if err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return response.Result, nil
}
func journalAppProvider(t *testing.T, root string) (*journalProtocolProvider, *journalProviderStore) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sdlc.db")
	p := journalAppProviderAt(t, root, path)
	// Initialize through a real write before querying the persisted run contract.
	if _, err := p.HandleComponentRequest(t.Context(), "storage", "create", json.RawMessage(`{"entity":"projects","body":{"name":"journal fixture"}}`)); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := timefmt.Format(time.Now())
	if _, err = db.Exec("UPDATE projects SET id='journal-project', created_at=?, updated_at=? WHERE name='journal fixture'", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES('task','journal-project','payload','todo',?,?)", now, now); err != nil {
		t.Fatal(err)
	}
	return p, &journalProviderStore{db: db}
}

func journalAppBindings(t *testing.T, root string, tr *journalAppTransport) (*mcp.DaemonTool, DaemonBindings) {
	t.Helper()
	tr.hostRoot = root
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}, Source: plugin.SourceBundled}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	reg := journalFixtureRegistry(t)
	provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
	b, err := ResolveDaemonBindings(root, reg, mcp.DispatchDeps{}, nil, nil, plugin.NewComponentRouter(pm), provider, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := b.Deps.EventSubscriber.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
	if c, ok := b.Deps.EscalationProvider.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
	return mcp.NewDaemonToolWithDeps(reg, b.Deps), b
}
func journalAppCall(t *testing.T, tool *mcp.DaemonTool, redispatch bool) (map[string]any, error) {
	t.Helper()
	args := map[string]any{"action": "enqueue", "task_id": "task", "workflow": "simple-pipeline", "prompt": "payload", "executor": "engine", "admission_key": "journal-key"}
	if redispatch {
		args["action"] = "redispatch"
		args["model"] = "model"
		delete(args, "prompt")
		delete(args, "workflow")
	}
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = args
	result, err := tool.Handle(t.Context(), req)
	if err != nil {
		return nil, err
	}
	if len(result.Content) == 0 {
		t.Fatal("empty result")
	}
	content, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatal("non-text result")
	}
	var out map[string]any
	if err = json.Unmarshal([]byte(content.Text), &out); err != nil {
		return nil, errors.New(content.Text)
	}
	if result.IsError {
		return out, errors.New(content.Text)
	}
	return out, nil
}
func TestResolveDaemonBindingsUnknownRetryMakesProgress(t *testing.T) {
	for _, red := range []bool{false, true} {
		for _, fault := range []string{"before_send", "lost_ack", "unattested", "missing_flag", "replacement", "check_use_race"} {
			t.Run(map[bool]string{false: "enqueue", true: "redispatch"}[red]+"/"+fault, func(t *testing.T) {
				root := characterizationAppIsolation(t)
				if red {
					characterizationSeedEscalation(t, root, "task")
				}
				provider, store := journalAppProvider(t, root)
				if red {
					if _, e := store.DB().Exec("UPDATE tasks SET status='escalated' WHERE id='task'"); e != nil {
						t.Fatal(e)
					}
				}
				tr := &journalAppTransport{provider: provider, store: store, fault: fault}
				if fault == "replacement" || fault == "check_use_race" {
					tr.fault = "lost_ack"
				}
				tool, _ := journalAppBindings(t, root, tr)
				var first map[string]any
				var err error
				if fault == "before_send" {
					first, err = journalAppCrashCall(t, tool, red, root)
				} else {
					first, err = journalAppCall(t, tool, red)
				}
				if err == nil {
					t.Fatal("fault did not produce uncertainty")
				}
				var replacedStore *journalProviderStore
				if fault == "replacement" || fault == "check_use_race" {
					replacement, storeB := journalAppProvider(t, root)
					replacedStore = storeB
					if fault == "replacement" {
						tr.provider = replacement
					} else {
						tr.afterContract = func() { tr.provider = replacement; tr.afterContract = nil }
					}
				}
				restarted, _ := journalAppBindings(t, root, tr)
				again, err := journalAppCall(t, restarted, red)
				held := fault == "unattested" || fault == "missing_flag" || fault == "replacement" || fault == "check_use_race"
				if held && err == nil || !held && err != nil {
					t.Fatalf("retry held=%v: first=%v again=%v error=%v rule=%s", held, first, again, err, journalRule(tr.lastEnqueueError))
				}
				if again["run_id"] != first["run_id"] || again["admission_key"] != first["admission_key"] || again["session_id"] != first["session_id"] || again["dispatched_at"] != first["dispatched_at"] {
					t.Fatalf("identity changed: %v -> %v", first, again)
				}
				wantCalls := 2
				// Receipt-first reconciliation reads retained acceptance and refuses a changed ledger before another enqueue.
				if fault == "unattested" || fault == "missing_flag" || fault == "replacement" || fault == "lost_ack" || fault == "check_use_race" {
					wantCalls = 1
				}
				if !tr.durableIntentObserved {
					t.Fatal("first exposure missing durable intent/namespace")
				}
				if tr.calls != wantCalls {
					t.Fatalf("queue calls=%d want=%d", tr.calls, wantCalls)
				}
				if fault == "lost_ack" {
					if tr.receiptReads == 0 {
						t.Fatal("acceptance was not read from retained provider receipt")
					}
					journalAssertAcceptedEvidence(t, root, first["run_id"])
				}
				if fault == "check_use_race" {
					var typed *plugin.ProtocolError
					if !errors.As(tr.lastLifecycleError, &typed) || typed.ErrorKind() != daemonproto.ErrorKindLifecycleNamespace {
						t.Fatalf("namespace race lacks typed refusal: %v", tr.lastLifecycleError)
					}
				}
				if len(tr.requests) > 1 && string(tr.requests[0]) != string(tr.requests[1]) {
					t.Fatal("resend changed frozen payload")
				}
				var rows int
				if err = store.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&rows); err != nil || rows != 1 {
					t.Fatalf("rows=%d err=%v", rows, err)
				}
				var status string
				if err = store.DB().QueryRow("SELECT status FROM work_sessions WHERE id=?", first["session_id"]).Scan(&status); err != nil || status != "active" {
					t.Fatalf("session=%s err=%v", status, err)
				}
				if replacedStore != nil {
					var duplicates int
					if err = replacedStore.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&duplicates); err != nil || duplicates != 0 {
						t.Fatalf("replacement namespace accepted duplicate: %d %v", duplicates, err)
					}
				}
				if red && tr.reopens != 1 {
					t.Fatalf("reopened %d times", tr.reopens)
				}
			})
		}
	}
}

func TestResolveDaemonBindingsOwnerLatchPreventsNegotiation(t *testing.T) {
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	tr := &journalAppTransport{provider: provider, store: store, fault: "lost_ack"}
	tool, b := journalAppBindings(t, root, tr)
	if _, e := journalAppCall(t, tool, false); e == nil {
		t.Fatal("not unknown")
	}
	calls, contracts := tr.calls, tr.negotiations
	pm := b.Router.Manager()
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}, Source: plugin.SourceBundled}, Transport: &journalAppTransport{provider: provider, store: store}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	// Query the public wrapped capability directly, so an earlier Service guard cannot mask it.
	_, e := b.Deps.LocalEnqueuer.(dispatch.SubmissionDedupProvider).SubmissionDedupContract(t.Context())
	if !plugin.IsDaemonRestartRequired(e) {
		t.Fatalf("owner change not latched: %v", e)
	}
	if _, e = journalAppCall(t, tool, false); e == nil {
		t.Fatal("latched retry accepted")
	}
	if tr.calls != calls || tr.negotiations != contracts {
		t.Fatal("latched backend touched")
	}
}

func journalAssertAcceptedEvidence(t *testing.T, root string, run any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var state string
	var evidence int
	if err = db.QueryRow("SELECT json_extract(state,'$.Outcome'),(SELECT count(*) FROM dispatch_provider_evidence WHERE run_id=s.run_id AND kind='acceptance') FROM dispatch_enqueue_submissions s WHERE run_id=?", run).Scan(&state, &evidence); err != nil || state != "accepted" || evidence != 1 {
		t.Fatalf("retained acceptance not settled: state=%s evidence=%d %v", state, evidence, err)
	}
}

// An abrupt adapter exit leaves the committed intent pending, without FinishSubmission.
type journalCrashBeforeSend struct{}

func journalAppCrashCall(t *testing.T, tool *mcp.DaemonTool, red bool, root string) (out map[string]any, err error) {
	t.Helper()
	defer func() {
		crash := recover()
		if _, ok := crash.(journalCrashBeforeSend); !ok {
			if crash != nil {
				panic(crash)
			}
			t.Fatal("crash boundary not reached")
		}
		db, e := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = db.Close() }()
		var run, key, session, stamp string
		var pending int
		if e = db.QueryRow("SELECT run_id,operation_key,session_ref,dispatched_at FROM dispatch_admissions").Scan(&run, &key, &session, &stamp); e != nil {
			t.Fatal(e)
		}
		if e = db.QueryRow("SELECT count(*) FROM dispatch_enqueue_attempts WHERE outcome='pending'").Scan(&pending); e != nil || pending != 1 {
			t.Fatalf("crash settled its intent: pending=%d %v", pending, e)
		}
		when, e := time.Parse(time.RFC3339Nano, stamp)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := when.MarshalJSON()
		if e != nil {
			t.Fatal(e)
		}
		var wireStamp string
		if e = json.Unmarshal(raw, &wireStamp); e != nil {
			t.Fatal(e)
		}
		out = map[string]any{"run_id": run, "admission_key": key, "session_id": session, "dispatched_at": wireStamp}
		err = errors.New("simulated crash after intent, before provider send")
	}()
	return journalAppCall(t, tool, red)
}

func journalRule(err error) string {
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		return fmt.Sprintf("%s/%s/%v", pe.Code, pe.ErrorKind(), pe.Details["rule"])
	}
	return "no protocol classifier"
}

// journalAppProviderAt starts a fresh provider process against an existing store.
func journalAppProviderAt(t *testing.T, root, path string) *journalProtocolProvider {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	binary, err := filepath.Abs(filepath.Join(filepath.Dir(source), "../plugin/bundled/staged/weft-local/bin/weft-local"))
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(binary, "journal-provider")
	tr.SetEnv("WEFT_DB", path)
	tr.SetEnv("WEFT_PROJECT_ROOT", root)
	tr.SetEnv("HOME", t.TempDir())
	tr.SetEnv("WEFT_HOME", t.TempDir())
	tr.SetEnv("WEFT_RUNTIME_DIR", t.TempDir())
	if err = tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err = plugin.ExchangeHandshake(tr, slog.Default(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	return &journalProtocolProvider{transport: tr}
}
