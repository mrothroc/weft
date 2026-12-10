package plugin

import (
	"errors"
	"reflect"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

type admissionStartTransport struct {
	mockTransport
	starts int
	err    error
}

func (tr *admissionStartTransport) Start() error {
	tr.starts++
	return tr.err
}

func TestOwnershipAdmissionSnapshotRetainsFailedPreferredDeclaration(t *testing.T) {
	for _, prior := range []bool{false, true} {
		name := "no_prior_owner"
		if prior {
			name = "replaces_prior_owner"
		}
		t.Run(name, func(t *testing.T) {
			pm := NewPluginManager()
			snapshot := coreplugin.ConfigSnapshot{}
			component := map[string]*Component{"telemetry": {Enabled: true}}
			pm.plugins["lower"] = reconcileTestPlugin("lower", SourceBundled, component)
			if prior {
				if _, err := pm.Reconcile(snapshot); err != nil {
					t.Fatal(err)
				}
			}
			cause := errors.New("activation failed")
			tr := &admissionStartTransport{err: cause}
			failed := reconcileTestPlugin("preferred", SourceProject, component)
			failed.Transport = tr
			pm.plugins["preferred"] = failed
			changes, err := pm.Reconcile(snapshot)
			if !errors.Is(err, cause) || failed.State != StateFailed {
				t.Fatalf("activation cause/state lost: %v, %s", err, failed.State)
			}
			var wantChanges []OwnershipChange
			if prior {
				wantChanges = []OwnershipChange{{Component: "telemetry", OldOwner: "lower"}}
			}
			if len(changes) != len(wantChanges) || (prior && !reflect.DeepEqual(changes, wantChanges)) {
				t.Fatalf("failed activation diff=%+v, want %+v", changes, wantChanges)
			}
			assertAdmissionSnapshot(t, pm, "", tr)
			if _, err := pm.Reconcile(snapshot); err != nil {
				t.Fatal(err)
			}
			assertAdmissionSnapshot(t, pm, "lower", tr)
			if failed.Error == nil || !errors.Is(failed.Error, cause) || tr.starts != 1 {
				t.Fatalf("snapshot/reconcile retried failure or lost cause: starts=%d error=%v", tr.starts, failed.Error)
			}
		})
	}
}

func assertAdmissionSnapshot(t *testing.T, pm *PluginManager, owner string, tr *admissionStartTransport) {
	t.Helper()
	notifications := 0
	unsubscribe := pm.OnOwnershipChange(func([]OwnershipChange) { notifications++ })
	defer unsubscribe()
	starts := tr.starts
	owners, preferred := pm.OwnershipAdmissionSnapshot()
	if owners["telemetry"] != owner || preferred["telemetry"] != "preferred" {
		t.Fatalf("actual=%v preferred=%v; want actual %q and preferred declaration", owners, preferred, owner)
	}
	owners["telemetry"], preferred["telemetry"] = "mutated", "mutated"
	nextOwners, nextPreferred := pm.OwnershipAdmissionSnapshot()
	if nextOwners["telemetry"] != owner || nextPreferred["telemetry"] != "preferred" || pm.OwnershipSnapshot()["telemetry"] != owner {
		t.Fatal("admission maps alias manager state or each other")
	}
	if notifications != 0 || tr.starts != starts {
		t.Fatalf("snapshot performed lifecycle effects: notifications=%d starts=%d", notifications, tr.starts)
	}
}

func TestOwnershipAdmissionSnapshotDoesNotActivateDeclarations(t *testing.T) {
	pm := NewPluginManager()
	tr := &admissionStartTransport{}
	mp := reconcileTestPlugin("loaded", SourceProject, map[string]*Component{"telemetry": {Enabled: true}})
	mp.Transport = tr
	pm.plugins["loaded"] = mp
	owners, preferred := pm.OwnershipAdmissionSnapshot()
	if len(owners) != 0 || preferred["telemetry"] != "loaded" || tr.starts != 0 || mp.State != StateLoaded || len(mp.ActiveComps) != 0 {
		t.Fatalf("snapshot activated or published a declaration: owners=%v preferred=%v starts=%d state=%s", owners, preferred, tr.starts, mp.State)
	}
	mp.Discovered.Manifest.Components.Get("telemetry").Enabled = false
	_, preferred = pm.OwnershipAdmissionSnapshot()
	if len(preferred) != 0 {
		t.Fatalf("disabled declaration retained: %v", preferred)
	}
}
