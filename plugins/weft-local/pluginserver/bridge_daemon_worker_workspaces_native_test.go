package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	sdk "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestWorktreePruneNativeOwnerWithoutLegacyTables(t *testing.T) {
	for _, arm := range []string{"resolved", "pending", "missing", "ambiguous-path", "relative-path", "metadata-conflict", "conflicting-task", "checkpoint", "unsettled-record", "external-effect", "unavailable-owner"} {
		t.Run(arm, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			f.store.DB().SetMaxOpenConns(1)
			disposition := executor.WorktreeInspectionOnly
			if arm == "unsettled-record" {
				disposition = executor.WorktreeRecoveryUnsettled
			}
			ws := f.acquire(t, executor.LeaseRef{Token: "native-orphan", Generation: "1"}, "ready", disposition)
			if arm == "external-effect" {
				path := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
				raw, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				var record executor.WorktreeRecord
				if e = json.Unmarshal(raw, &record); e != nil {
					t.Fatal(e)
				}
				// A supported historical managed record can retain an unattributed
				// pending effect; do not invent an attribution manifest.
				record.Version = 4
				record.ExternalEffect = &executor.ExternalEffectRecord{Scope: executor.ExternalEffectScope, Ordinal: 1, Status: "pending", ConfigDigest: strings.Repeat("a", 64), BaselineDigest: strings.Repeat("b", 64)}
				raw, e = json.Marshal(record)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(path, raw, 0600); e != nil {
					t.Fatal(e)
				}
			}
			native := f.store.DecisionContextStore()
			contract, err := native.DispatchAcceptanceContract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if arm != "missing" {
				task, path := "task-native-orphan", ws.RootDir
				if arm == "relative-path" {
					path = "relative/workspace"
				}
				if arm == "ambiguous-path" {
					path = ""
				}
				if arm == "conflicting-task" {
					task = "another-task"
				}
				now := time.Now().UTC()
				resolved := &now
				d := sdk.OutsideDecisionView{ID: "inspection", EntityRef: task, Revision: "initial", Origin: "legacy", Question: "Inspect workspace", Options: []string{}, Metadata: map[string]string{}, CreatedAt: now, ResolvedAt: resolved, ConsumptionState: "unclaimed", WorktreePath: path}
				if arm == "metadata-conflict" {
					d.Metadata["worktree_path"] = filepath.Join(f.source, "other-workspace")
				}
				if err = native.WithTx(t.Context(), func(tx storage.Store) error {
					return tx.(storage.DecisionRepository).CreateTaskDecision(t.Context(), storage.DecisionRecord{ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.source, Decision: d})
				}); err != nil {
					t.Fatal(err)
				}
				if arm == "resolved" || arm == "pending" {
					d.ID = "later-inspection"
					if arm == "pending" {
						d.ResolvedAt = nil
					}
					if err = native.WithTx(t.Context(), func(tx storage.Store) error {
						return tx.(storage.DecisionRepository).CreateTaskDecision(t.Context(), storage.DecisionRecord{ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.source, Decision: d})
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if arm == "checkpoint" {
				if _, err = f.store.DB().Exec(`INSERT INTO gate_checkpoints(task_id,lease_token,workspace_path,created_at,expires_at) VALUES('task-native-orphan','native-orphan',?,datetime('now'),datetime('now','+1 day'))`, ws.RootDir); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = f.store.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
				t.Fatal(err)
			}
			daemonPath := filepath.Join(f.source, ".weft", "daemon.db")
			daemon, err := sql.Open("sqlite", daemonPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = daemon.Exec(`CREATE TABLE pruning_probe(id TEXT)`); err != nil {
				t.Fatal(err)
			}
			if err = daemon.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if arm == "unavailable-owner" {
				if _, err = f.store.DB().Exec(`DROP TABLE decision_selection_authorizations`); err != nil {
					t.Fatal(err)
				}
			}
			waits := f.store.DB().Stats().WaitCount
			err = pruneWorkerWorkspaces(ctx, native, f.source, f.runtime, time.Now().UTC())
			if arm == "unavailable-owner" {
				if err == nil {
					t.Fatal("missing owner evidence permitted pruning")
				}
				requirePruneRoot(t, ws, true)
				return
			}
			if err != nil {
				t.Fatalf("native production pruner: %v", err)
			}
			removed := arm == "resolved"
			requirePruneRoot(t, ws, !removed)
			if removed {
				if _, err = os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "record.json")); !os.IsNotExist(err) {
					t.Fatal("managed metadata not finalized", err)
				}
			}
			if f.store.DB().Stats().WaitCount != waits {
				t.Fatal("pruner reentered root connection pool")
			}
			daemon, err = sql.Open("sqlite", daemonPath)
			if err != nil {
				t.Fatal(err)
			}
			var legacy int
			if err = daemon.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('escalations','_escalation_meta','decision_inbox','_decision_inbox_meta')`).Scan(&legacy); err != nil {
				t.Fatal(err)
			}
			if err = daemon.Close(); err != nil {
				t.Fatal(err)
			}
			if legacy != 0 {
				t.Fatal("native pruner opened legacy core store")
			}
			if removed {
				if _, err = os.Stat(f.reportPath()); !os.IsNotExist(err) {
					t.Fatal("empty report was not finalized", err)
				}
				return
			}
			raw, err := os.ReadFile(f.reportPath())
			if err != nil {
				t.Fatal(err)
			}
			var report worktreePruneReport
			if err = json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if !report.Complete || len(report.Retained) != map[bool]int{true: 0, false: 1}[removed] {
				t.Fatal("unexpected pruning report", string(raw))
			}
		})
	}
}
