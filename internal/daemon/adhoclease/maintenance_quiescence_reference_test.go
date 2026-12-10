//go:build darwin || linux

package adhoclease_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestMaintenanceQuiescenceSignedBindingDrain(t *testing.T) {
	for _, proven := range []bool{false, true} {
		name := "local-closed-unproven"
		if proven {
			name = "confirmed-release"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			g, b, req := issuerRequest(t, f)
			reserve, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
			if err != nil {
				t.Fatal(err)
			}
			confirm := func(p daemonproto.AdhocEffectParams, phase string) {
				receipt, err := daemonproto.NewAdhocEffectReceipt(p, phase, "")
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
				if err != nil {
					t.Fatal(err)
				}
				if err := f.store.ResolveTaskEffect(t.Context(), g, p, raw); err != nil {
					t.Fatal(err)
				}
			}
			confirm(reserve, "reserved")
			if err := f.store.Fence(t.Context(), g); err != nil {
				t.Fatal(err)
			}
			if proven {
				req.Kind, req.OperationID = "release", "release-operation"
				release, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
				if err != nil {
					t.Fatal(err)
				}
				confirm(release, "closed")
				observeClear(t, f)
			} else {
				// A local phase is not the retained provider guard-absence receipt.
				if _, err := f.db.Exec("UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=?", b.ID); err != nil {
					t.Fatal(err)
				}
				called := false
				err := adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error { called = true; return nil })
				quiescenceReason(t, err, "bindings_active")
				if called {
					t.Fatal("unproven signed binding certified")
				}
			}
		})
	}
}
