package recoverytest

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

const wantInspectionGuidance = "inspection-only: use weft workspace recovery-discard for eligible ad hoc workspaces"

func TestWorkspaceRecoveryInspectionGuidance(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	t.Run("list", func(t *testing.T) {
		out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Entries []workspaceRecoveryEntry
		}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Entries) != 1 || result.Entries[0].Reclaimable || result.Entries[0].Reason != wantInspectionGuidance {
			t.Fatalf("unexpected inspection reason: %s", out)
		}
		t.Log(result.Entries[0].Reason)
	})
	t.Run("reclaim", func(t *testing.T) {
		_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard=true")
		if _, statErr := os.Stat(record.RootDir); statErr != nil {
			t.Fatalf("reclaim changed the inspection tree: %v", statErr)
		}
		if err == nil || err.Error() != "workspace recovery refused: "+wantInspectionGuidance {
			t.Fatalf("unexpected reclaim reason: %v", err)
		}
		t.Log(err)
	})
}

func TestWorkspaceRecoveryDiscardPreEngineEscalation(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	sibling, _ := f.workspace(t, "sibling-run", "")
	if record.State != "ready" || record.RecoveryDisposition != "inspection-only" {
		t.Fatalf("incorrect on-disk fixture: %s/%s", record.State, record.RecoveryDisposition)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var drains int
	var terminalPayload string
	if err := db.QueryRow("SELECT (SELECT count(*) FROM adhoc_execution_drains WHERE lease_token=o.lease_token),payload FROM adhoc_operations o WHERE run_id=? AND kind='escalate' AND state='confirmed'", record.RunID).Scan(&drains, &terminalPayload); err != nil {
		t.Fatal(err)
	}
	if drains != 0 || strings.Contains(terminalPayload, "artifact_recovery") {
		t.Fatal("fixture has an engine launch or artifact recovery")
	}
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "finished inspection")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(record.RootDir)); !os.IsNotExist(err) {
		t.Fatalf("discard left the workspace slot: %v", err)
	}
	if strings.Contains(clifixture.WorkspaceGit(t, f.source, "worktree", "list", "--porcelain"), record.RootDir) {
		t.Fatal("discard left a Git worktree registration")
	}
	if _, err := os.Stat(sibling.RootDir); err != nil {
		t.Fatalf("discard removed sibling: %v", err)
	}
	if got := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch); got != record.BaseCommit {
		t.Fatalf("discard lost branch: %s", got)
	}
	var payload, state, created, confirmed string
	if err := db.QueryRow("SELECT payload,state,created_at,confirmed_at FROM adhoc_operations WHERE run_id=? AND kind='reconcile'", record.RunID).Scan(&payload, &state, &created, &confirmed); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"discard_inspection_workspace", record.WorkspaceID, digest, "finished inspection", "uid:"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("discard audit lacks %q", want)
		}
	}
	if state != "confirmed" || created == "" || confirmed == "" {
		t.Fatalf("discard audit state=%s created=%q confirmed=%q", state, created, confirmed)
	}
	t.Log(out)
}

func TestWorkspaceRecoveryDiscardRefusesHeldMaterial(t *testing.T) {
	for _, tc := range []struct {
		name, update string
	}{
		{"active", "UPDATE adhoc_grants SET state='active' WHERE lease_token=?"},
		{"expired", "UPDATE adhoc_grants SET state='active',expires_at='2000-01-01T00:00:00.000000000Z' WHERE lease_token=?"},
		{"settling", "UPDATE adhoc_grants SET state='settling' WHERE lease_token=?"},
		{"unconfirmed", "UPDATE adhoc_operations SET state='refused' WHERE lease_token=? AND kind='escalate'"},
		{"open-attachment", "INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase) VALUES('fixture',?,'owner','store','task','actor','held')"},
		{"pending-operation", "UPDATE adhoc_operations SET state='pending',kind='progress' WHERE lease_token=? AND kind='lease_ack'"},
		{"unknown-drain", "INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at) VALUES('fixture',?,1,'fixture','unknown','fixture')"},
		{"malformed-drain", "INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at,drain_receipt) VALUES('fixture',?,1,'fixture','drained','fixture','{}')"},
		{"stale-activity", ""},
		{"external-effect", ""},
		{"retained-checkpoint", ""},
		{"git-lock", ""},
		{"changed-digest", ""},
		{"unsettled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			disposition := "inspection"
			switch tc.name {
			case "unsettled":
				disposition = ""
			case "retained-checkpoint":
				disposition = "inspection-checkpoint"
			}
			record, digest := f.workspace(t, "held-run", disposition)
			db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			if tc.update != "" {
				result, err := db.Exec(tc.update, record.LeaseToken)
				if err != nil {
					t.Fatal(err)
				}
				n, err := result.RowsAffected()
				if err != nil || n != 1 {
					t.Fatalf("fault fixture modified %d rows: %v", n, err)
				}
			}
			switch tc.name {
			case "git-lock":
				clifixture.WorkspaceGit(t, f.source, "worktree", "lock", record.RootDir)
			case "changed-digest":
				digest = strings.Repeat("f", 64)
			case "stale-activity":
				if err := os.WriteFile(filepath.Join(filepath.Dir(record.RootDir), "activity-stale.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "external-effect":
				record.ExternalEffect.Status = "pending"
				record.ExternalEffect.Ordinal = 1
				record.ExternalEffect.ConfigDigest = strings.Repeat("a", 64)
				record.ExternalEffect.BaselineDigest = strings.Repeat("b", 64)
				record.ExternalEffect.ManifestDigest = strings.Repeat("c", 64)
				record.ExternalEffect.AttributionVersion = 1
				raw, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(record.RootDir), "record.json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
				digest = executor.ManagedWorktreeRecordDigest(record)
			}
			cmd := recoveryCommand(t, "recovery-discard")
			if out, err := callRecoveryCommand(t, cmd, record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "inspect refusal"); err == nil {
				t.Fatalf("discard accepted held material: %s", out)
			}
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatalf("refusal lost tree: %v", err)
			}
			if !strings.Contains(clifixture.WorkspaceGit(t, f.source, "worktree", "list", "--porcelain"), record.RootDir) {
				t.Fatal("refusal lost worktree registration")
			}
			var audits int
			if err := db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE run_id=? AND kind='reconcile'", record.RunID).Scan(&audits); err != nil || audits != 0 {
				t.Fatalf("preflight refusal recorded %d discard intents: %v", audits, err)
			}
			t.Log("refusal left the tree and registration with no discard intent")
		})
	}
}

func TestWorkspaceRecoveryDiscardTaskBackedTerminal(t *testing.T) {
	for _, fault := range []string{"provider-accepted", "provider-refused", "provider-unresolved"} {
		t.Run(fault, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "provider-run", fault)
			db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			var state, phase string
			if err := db.QueryRow("SELECT o.state,b.phase FROM adhoc_operations o JOIN adhoc_task_bindings b USING (lease_token) WHERE o.kind='escalate' AND o.run_id=?", record.RunID).Scan(&state, &phase); err != nil || state != "confirmed" || phase != "closed" {
				t.Fatalf("fixture lacks confirmed host receipt and closed binding: %s/%s: %v", state, phase, err)
			}
			if fault == "provider-unresolved" {
				if _, err := db.Exec("UPDATE adhoc_issued_references SET outcome=NULL,outcome_kind=NULL WHERE lease_token=? AND operation_id='release-operation'", record.LeaseToken); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "finish inspection")
			if fault == "provider-accepted" {
				if _, statErr := os.Lstat(record.RootDir); err != nil || !os.IsNotExist(statErr) {
					t.Fatalf("accepted provider receipt did not permit discard: %v, %v\n%s", err, statErr, out)
				}
				t.Log("accepted provider receipt permitted discard")
				return
			}
			if _, statErr := os.Lstat(record.RootDir); statErr != nil {
				t.Fatalf("discard removed the tree despite the provider outcome: %v\n%s", statErr, out)
			}
			if err == nil {
				t.Fatalf("discard accepted unresolved or refused provider outcome: %s", out)
			}
			t.Log("provider outcome refused and tree retained")
		})
	}
}

func TestWorkspaceRecoveryDiscardMetadataRetry(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	slot := filepath.Dir(record.RootDir)
	extra := filepath.Join(slot, "fixture-extra-file")
	if err := os.WriteFile(extra, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := recoveryCommand(t, "recovery-discard")
	flags := []string{record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "finish inspection"}
	out, err := callRecoveryCommand(t, cmd, flags...)
	if err == nil || !strings.Contains(err.Error(), "confirmed with metadata pending") || !strings.Contains(err.Error(), "weft workspace recovery-discard") {
		t.Fatalf("missing partial discard diagnostic: %v\n%s", err, out)
	}
	t.Log(err)
	if _, err := os.Lstat(record.RootDir); !os.IsNotExist(err) {
		t.Fatalf("tree unexpectedly survived: %v", err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		t.Run(fmt.Sprintf("readback-%d", i), func(t *testing.T) {
			if out, err := callRecoveryCommand(t, cmd, flags...); err != nil || !strings.Contains(out, record.WorkspaceID) {
				t.Fatalf("exact readback failed: %v\n%s", err, out)
			}
			if _, err := os.Lstat(slot); !os.IsNotExist(err) {
				t.Fatalf("metadata still present: %v", err)
			}
		})
	}
}
