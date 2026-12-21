package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/reconcile/daemon"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestReleaseReconcileSnapshot(t *testing.T) {
	ctx := t.Context()
	t.Setenv("WEFT_WORKSPACE", "")
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "demo", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := local.New(path, local.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	registry := NewRegistry()
	RegisterPluginHandlers(registry, p)
	route := daemon.Route(func(ctx context.Context, req *transport.Request) (*transport.Response, error) {
		raw, err := registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
		return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw}, err
	})
	ref := entity.Ref{Kind: "release", ID: rel.ID}
	s, err := route.Snapshot(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Definition(ref); err != nil || s.Current != rel.Status || s.ProcessName != model.ReleaseProcessName || s.ProcessYAML != string(workflows.MustRead(model.ReleaseProcessName)) || len(s.Bindings) != 2 {
		t.Fatalf("snapshot %+v: %v", s, err)
	}
	plan, ship := s.Bindings[0], s.Bindings[1]
	if plan.Mode != reconcile.Expensive || plan.Gate != "plan_review" || !plan.Remedy.Valid() || ship.Mode != reconcile.ObserveOnly || ship.Gate != "release_shipped" || plan.BindingIndex != 0 || ship.BindingIndex != 0 {
		t.Fatalf("declarations: %+v", s.Bindings)
	}
	o := reconcile.Observation{Identity: s.Identity, Binding: plan.Binding}
	if _, err := route.ObserveGate(ctx, o); err == nil {
		t.Fatal("ran plan review directly")
	}
	raw, err := json.Marshal(daemonproto.ReconcileObserveParams{Observation: o, ObserveOnly: false})
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.HandleRequest(ctx, "false", "daemon", daemonproto.MethodReconcileObserveGate, raw)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != transport.ProtocolCodeInvalid || pe.ErrorKind() != "" {
		t.Fatalf("false observe_only: %v", err)
	}
	rt, err := route.Runtime(ctx, s.Identity)
	if err != nil || rt.Applicability != "none" || rt.ProcessOrigin != "fixed" || rt.RuntimeRevision != s.Revision {
		t.Fatalf("runtime: %+v %v", rt, err)
	}
	for r, want := range map[entity.Ref]string{{Kind: "release", ID: "unknown"}: "entity_not_found", {Kind: "task", ID: rel.ID}: "lifecycle_unsupported"} {
		_, err := route.Snapshot(ctx, r)
		var refusal *reconcile.Refusal
		if !errors.As(err, &refusal) || refusal.Reason != want {
			t.Errorf("%v: got %v want %s", r, err, want)
		}
	}
}
