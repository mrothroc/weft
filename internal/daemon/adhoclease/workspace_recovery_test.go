package adhoclease_test

import (
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestWorkspaceRecoveryUsesNativeHolds(t *testing.T) {
	for _, fault := range []string{"ready", "live", "expired-live", "uncertain-operation", "unknown-drain", "open-attachment"} {
		t.Run(fault, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			r := executor.WorktreeRecord{RunID: g.Run.RunID, WorkspaceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RootDir: filepath.Join(f.config.Layout.Workspaces(), "fixture"), SourceRoot: g.SourceRoot, State: "ready", RecoveryDisposition: executor.WorktreeRecoveryUnsettled, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation}
			if fault == "uncertain-operation" {
				if err := f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Active); err != nil {
					t.Fatal(err)
				}
			}
			reason, err := executor.AppendArtifactRecovery("fixture failure", &executor.ArtifactRecovery{Version: 1, RunID: r.RunID, Stage: "compose", Visit: 1, WorkspaceID: r.WorkspaceID, WorkspaceRoot: r.RootDir, Disposition: r.RecoveryDisposition, Validation: "unvalidated", Outputs: []executor.ArtifactRecoveryOutput{{Name: "result", Path: ".weft/artifacts/result.md", Observation: "present"}}})
			if err != nil {
				t.Fatal(err)
			}
			op, err := adhoclease.NewOperation("fail", map[string]string{"reason": reason})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
				t.Fatal(err)
			}
			if fault != "live" && fault != "expired-live" {
				if err := f.store.Fence(t.Context(), g); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "expired-live" {
				if _, err := f.db.Exec(`UPDATE adhoc_grants SET expires_at=? WHERE lease_token=?`, timefmt.Format(time.Now().UTC().Add(-time.Hour)), g.Run.Lease.Token); err != nil {
					t.Fatal(err)
				}
			}
			// These are native-store fault fixtures; no other context is opened.
			if fault == "unknown-drain" {
				if _, err := f.db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at) VALUES('fixture',?,1,'fixture','unknown',?)`, g.Run.Lease.Token, timefmt.Format(time.Now().UTC())); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "open-attachment" {
				if _, err := f.db.Exec(`INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase) VALUES('fixture',?,'owner','store','subject','actor','held')`, g.Run.Lease.Token); err != nil {
					t.Fatal(err)
				}
			}
			a, err := adhoclease.OpenEffectAttachment(t.Context(), f.config.Path, f.config.Layout, f.config.IssuerDirectory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			d, err := a.InspectWorkspaceRecovery(t.Context(), r)
			if fault == "ready" {
				if err != nil || d == nil || d.Stage != "compose" {
					t.Fatalf("retired recovery refused: %+v %v", d, err)
				}
			} else if err == nil {
				t.Fatalf("native %s hold bypassed: %+v", fault, d)
			}
		})
	}
}
