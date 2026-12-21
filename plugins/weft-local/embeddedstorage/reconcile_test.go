package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/reconcile/daemon"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/plugin"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func reconcileFixture(t *testing.T) (context.Context, v2DeployFixture, daemon.Route, reconcile.Request) {
	t.Helper()
	t.Setenv("WEFT_WORKSPACE", "")
	f := newV2DeployFixture(t)
	ctx := fixtureReviewContext(t, embeddedV2Provider)
	var path string
	if err := f.store.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	p, err := local.New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	route := func(ctx context.Context, req *transport.Request) (*transport.Response, error) {
		raw, err := ReconcileRelease(ctx, req.Method, req.Params, p.ReadReconcile)
		return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw}, err
	}
	return ctx, f, route, reconcile.Request{Entity: entity.Ref{Kind: "release", ID: f.release}, Target: "deployed"}
}

func deployObservation(s reconcile.Snapshot) reconcile.Observation {
	return reconcile.Observation{Identity: s.Identity, Binding: reconcile.Binding{Edge: reconcile.Edge{From: "in_progress", To: "deployed"}, Gate: "release_shipped"}}
}

func TestReleaseReconcileMatchesDeployGate(t *testing.T) {
	ctx, f, route, req := reconcileFixture(t)
	rel, err := f.store.GetRelease(ctx, f.release)
	if err != nil {
		t.Fatal(err)
	}
	def, err := cachedReleaseLifecycleDefinition()
	if err != nil {
		t.Fatal(err)
	}
	for _, pass := range []bool{true, false} {
		before, err := route.Snapshot(ctx, req.Entity)
		if err != nil {
			t.Fatal(err)
		}
		if !pass {
			if _, err := f.store.CreateTask(ctx, model.CreateTask{ProjectID: rel.ProjectID, ReleaseID: f.release, Title: "Finish notes"}); err != nil {
				t.Fatal(err)
			}
			_, err = route.ObserveGate(ctx, deployObservation(before))
			var refusal *reconcile.Refusal
			if !errors.As(err, &refusal) || refusal.Reason != "snapshot_mismatch" {
				t.Fatalf("stale evidence: %v", err)
			}
		}
		evidence, err := buildReleaseTransitionEvidence(ctx, f.store, f.release, rel.Status, req.Target, service.ReleaseTransitionIntent{})
		if err != nil {
			t.Fatal(err)
		}
		want, err := transition.Run(ctx, def, rel.Status, req.Target, evidence, releaseTransitionGates)
		if err != nil || want.Accepted != pass {
			t.Fatalf("deploy: %+v %v", want, err)
		}
		view, err := releaseSnapshot(ctx, f.store, req.Entity)
		if err != nil {
			t.Fatal(err)
		}
		o := deployObservation(view.snapshot)
		raw, err := view.observe(ctx, o)
		if err != nil || raw.Passed != pass || !reflect.DeepEqual(raw.Violations, want.Violations) {
			t.Fatalf("raw %+v want %+v: %v", raw, want, err)
		}
		got, err := route.ObserveGate(ctx, o)
		if err != nil || got.Passed != pass || pass && len(got.Violations) != 0 || !pass && !reflect.DeepEqual(got.Violations, want.Violations) {
			t.Fatalf("wire %+v want %+v: %v", got, want, err)
		}
	}
}

func TestReleaseReconcileIsReadOnly(t *testing.T) {
	ctx, f, route, req := reconcileFixture(t)
	// SQLiteStore uses one connection. PRAGMA data_version on this idle
	// store detects any commit from the separate inspection connections.
	state := func() string {
		var version int
		if err := f.store.DB().QueryRowContext(ctx, "PRAGMA data_version").Scan(&version); err != nil {
			t.Fatal(err)
		}
		attempts, err := f.store.LatestReleaseReviewAttempts(ctx, f.release)
		if err != nil {
			t.Fatal(err)
		}
		reviews, err := f.store.ListReviewResults(ctx, storage.ReviewResultFilter{ReleaseID: f.release})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]any{version, attempts, reviews, releaseStatus(t, f), decisionRowCount(t, f)})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := state()
	s, err := route.Snapshot(ctx, req.Entity)
	if err != nil {
		t.Fatal(err)
	}
	o := deployObservation(s)
	if _, err = route.ObserveGate(ctx, o); err != nil {
		t.Fatal(err)
	}
	if _, err = route.Runtime(ctx, s.Identity); err != nil {
		t.Fatal(err)
	}
	o.BindingIndex++
	if _, err = route.ObserveGate(ctx, o); err == nil {
		t.Fatal("accepted wrong ordinal")
	}
	t.Setenv("WEFT_WORKSPACE", "unknown")
	if _, err = route.Runtime(ctx, s.Identity); err == nil {
		t.Fatal("lost read authority ignored")
	}
	if state() != before {
		t.Fatal("observation changed the store")
	}
}

func TestReleaseReconcileReportCanBeEmpty(t *testing.T) {
	ctx, _, route, req := reconcileFixture(t)
	manifest, err := plugin.ParseManifest(local.ManifestYAML)
	if err != nil {
		t.Fatal(err)
	}
	q := reconciliation.Inquiry{Route: route}
	var base bool
	for _, capability := range manifest.Components.Get("daemon").Capabilities {
		switch capability.Name {
		case daemonproto.CapabilityReconcile:
			base = true
		case daemonproto.CapabilityReconcileRuntime:
			q.RuntimeSupported = true
		}
	}
	if !base {
		t.Fatal("missing reconcile capability")
	}
	report, err := q.Run(ctx, req)
	if err != nil || report.Next == nil || len(report.Items) != 0 {
		t.Fatalf("passing release: %+v %v", report, err)
	}
	q.RuntimeSupported = false
	report, err = q.Run(ctx, req)
	if err != nil || len(report.Items) != 1 || report.Items[0].Reason != "runtime_unavailable" {
		t.Fatalf("missing capability: %+v %v", report, err)
	}
}

func TestReleaseReconcileRechecksWorkspace(t *testing.T) {
	ctx, f, route, req := reconcileFixture(t)
	rel, err := f.store.GetRelease(ctx, f.release)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateProject(ctx, model.CreateProject{Name: "unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := f.store.CreateWorkspace(ctx, model.CreateWorkspace{Name: "selected"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{other.ID, rel.ProjectID} {
		if _, err = f.store.AssignWorkspace(ctx, ws.Name, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WEFT_WORKSPACE", ws.Name)
	s, err := route.Snapshot(ctx, req.Entity)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.UnassignWorkspace(ctx, ws.Name, rel.ProjectID); err != nil {
		t.Fatal(err)
	}
	denied := func(err error) {
		t.Helper()
		var refusal *reconcile.Refusal
		if !errors.As(err, &refusal) || refusal.Reason != "access_denied" {
			t.Fatalf("removed membership: %v", err)
		}
	}
	_, err = route.Snapshot(ctx, req.Entity)
	denied(err)
	_, err = route.ObserveGate(ctx, deployObservation(s))
	denied(err)
	_, err = route.Runtime(ctx, s.Identity)
	denied(err)
}
