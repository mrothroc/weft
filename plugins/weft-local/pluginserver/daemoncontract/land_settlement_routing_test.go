package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type landSettlementTransport struct {
	landRegistryTransport
	calls []string
}

func (tr *landSettlementTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	tr.calls = append(tr.calls, req.Component+"/"+req.Method)
	return tr.landRegistryTransport.Send(ctx, req)
}

func TestLandSettlementRoutesToStorageOwner(t *testing.T) {
	root := settlementProjectRoot(t)
	storageProvider, store, task := settlementFixture(t, root, "")
	gatesProvider, gatesStore, decoy := settlementFixture(t, root, task.ID)
	storageRegistry := pluginserver.NewRegistry()
	gatesRegistry := pluginserver.NewRegistry()
	for _, f := range []struct {
		p *weftlocal.Plugin
		r *pluginserver.Registry
	}{{storageProvider, storageRegistry}, {gatesProvider, gatesRegistry}} {
		if _, err := pluginserver.RegisterStdioHandlers(f.r, f.p, nil); err != nil {
			t.Fatal(err)
		}
		if err := pluginserver.ValidateOrdering(f.r); err != nil {
			t.Fatal(err)
		}
	}
	storageTransport := &landSettlementTransport{landRegistryTransport: landRegistryTransport{registry: storageRegistry}}
	gatesTransport := &landSettlementTransport{landRegistryTransport: landRegistryTransport{registry: gatesRegistry}}
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	for _, f := range []struct {
		name, component string
		tr              *landSettlementTransport
	}{{"storage-fixture", "storage", storageTransport}, {"gates-fixture", "gates", gatesTransport}} {
		pm.InsertTestPlugin(f.name, &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceBundled, Manifest: &plugin.Manifest{
				Name: f.name, Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{
					f.component: {Enabled: true},
				}),
			}},
			State: plugin.StateActive, Transport: f.tr, ActiveComps: map[string]bool{f.component: true},
		})
	}
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings("storage", "gates"), func(string) error { return nil })
	req := settlementRequest(t, root, task.ID)
	result, failure := (landqueue.SettlementClient{Router: router}).Settle(t.Context(),
		landqueue.Item{Key: req.ItemKey}, landqueue.Admission{Source: req.Source, OwnerInput: req.OwnerInput},
		landqueue.Entry{Confirmed: true, Operation: req.OperationID,
			Prepare: &wire.GitLandPrepareResponse{
				GitLandPrepareRequest: wire.GitLandPrepareRequest{Scope: req.Scope}, CandidateTreeOID: req.VerifiedTreeOID,
			},
			Receipt:  &wire.GitLandApplyResponse{AppliedCommitOID: req.AppliedCommitOID},
			Readback: &wire.GitLandReadTargetResponse{CommitOID: req.AppliedCommitOID, TreeOID: req.VerifiedTreeOID},
		})
	if failure != nil || result.Disposition != "applied" || result.Task != task.ID {
		t.Errorf("settlement = %+v, failure = %+v", result, failure)
	}
	if !slices.Equal(storageTransport.calls, []string{"storage/" + wire.MethodLandSettle}) || len(gatesTransport.calls) != 0 {
		t.Errorf("settlement calls: storage=%v gates=%v", storageTransport.calls, gatesTransport.calls)
	}
	after, err := store.GetTask(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusCompleted {
		t.Errorf("storage task status = %s, want completed", after.Status)
	}
	logs, err := store.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(logs, func(row model.WorkLog) bool {
		return row.EventType == "complete" && strings.Contains(row.Summary, req.AppliedCommitOID) && strings.Contains(row.Summary, req.VerifiedTreeOID)
	}) {
		t.Errorf("storage completion log lacks confirmed commit and tree: %+v", logs)
	}
	assertSettlementTaskUntouched(t, gatesStore, decoy)
}

func TestLandSettlementGatesRefusesWithoutStoreEffect(t *testing.T) {
	root := settlementProjectRoot(t)
	p, store, task := settlementFixture(t, root, "")
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterGateHandlers(registry, p)
	body, err := json.Marshal(settlementRequest(t, root, task.ID))
	if err != nil {
		t.Fatal(err)
	}
	result, err := registry.HandleRequest(t.Context(), "settle", "gates", wire.MethodLandSettle, body)
	protocol, ok := err.(*transport.ProtocolError)
	if result != nil || !ok || protocol.Code != transport.ProtocolCodeForbidden || protocol.ErrorKind() != "settlement_storage_owner_required" {
		t.Errorf("gates settlement = %s, %v, want structured storage-owner refusal", result, err)
	}
	assertSettlementTaskUntouched(t, store, task)

	t.Run("wrong root on storage", func(t *testing.T) {
		if _, err := pluginserver.RegisterStorageHandlers(registry, p); err != nil {
			t.Fatal(err)
		}
		req := settlementRequest(t, root, task.ID)
		req.Scope.Project = filepath.Join(root, "different-project")
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		result, err := registry.HandleRequest(t.Context(), "settle", "storage", wire.MethodLandSettle, body)
		var protocol *transport.ProtocolError
		if result != nil || !errors.As(err, &protocol) || protocol.Code != transport.ProtocolCodeUnauthorized {
			t.Fatalf("wrong-root settlement = %s, %v", result, err)
		}
		assertSettlementTaskUntouched(t, store, task)
	})

	t.Run("does not open a store", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "unused.db")
		p, err := weftlocal.New(path, weftlocal.WithProjectRoot(root))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		registry := pluginserver.NewRegistry()
		pluginserver.RegisterGateHandlers(registry, p)
		_, err = registry.HandleRequest(t.Context(), "settle", "gates", wire.MethodLandSettle, body)
		var protocol *transport.ProtocolError
		if !errors.As(err, &protocol) || protocol.ErrorKind() != "settlement_storage_owner_required" {
			t.Fatalf("gates refusal = %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gates-only settlement touched the storage path: %v", err)
		}
	})
}

func settlementProjectRoot(t *testing.T) string {
	t.Helper()
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func settlementFixture(t *testing.T, root, taskID string) (*weftlocal.Plugin, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "Settlement fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "Settlement task"})
	if err != nil {
		t.Fatal(err)
	}
	if taskID != "" {
		// Give the fresh, unreferenced decoy the same ID in its independent store.
		if _, err = store.DB().ExecContext(t.Context(), "UPDATE tasks SET id = ? WHERE id = ?", taskID, task.ID); err != nil {
			t.Fatal(err)
		}
		task, err = store.GetTask(t.Context(), taskID)
		if err != nil {
			t.Fatal(err)
		}
	}
	return p, store, task
}

func settlementRequest(t *testing.T, root, taskID string) wire.LandSettlementRequest {
	t.Helper()
	input, err := json.Marshal(map[string]string{"task_id": taskID})
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, ".git")
	return wire.LandSettlementRequest{
		Scope:   wire.GitLandScope{Project: root, Repository: repo, TargetRef: "refs/heads/main"},
		ItemKey: "item", OperationID: "operation",
		Source:           wire.GitLandSource{Repository: repo, Ref: "refs/heads/result", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)},
		AppliedCommitOID: strings.Repeat("a", 40), VerifiedTreeOID: strings.Repeat("b", 40), OwnerInput: input,
	}
}

func assertSettlementTaskUntouched(t *testing.T, store *sqlite.SQLiteStore, before *model.Task) {
	t.Helper()
	after, err := store.GetTask(t.Context(), before.ID)
	if err != nil {
		t.Fatal(err)
	}
	logs, logErr := store.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: before.ID})
	progress, progressErr := store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: before.ID})
	if after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) || logErr != nil || len(logs) != 0 || progressErr != nil || len(progress) != 0 {
		t.Errorf("gates task changed: status=%s (was %s), version=%v (was %v), work logs=%v (%v), progress=%v (%v)",
			after.Status, before.Status, after.UpdatedAt, before.UpdatedAt, logs, logErr, progress, progressErr)
	}
}
