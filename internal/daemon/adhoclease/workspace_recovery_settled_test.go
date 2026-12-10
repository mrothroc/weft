//go:build darwin || linux

package adhoclease_test

import (
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestInspectWorkspaceRecoveryAfterBindingSettlement(t *testing.T) {
	_, a, record := settledWorkspaceFixture(t)
	if _, err := a.InspectWorkspaceRecovery(t.Context(), record); err != nil {
		t.Fatalf("inspect workspace after confirmed binding settlement: %v", err)
	}
}

func settledWorkspaceFixture(t *testing.T) (*fixture, *adhoclease.EffectAttachment, executor.WorktreeRecord) {
	t.Helper()
	f := newFixture(t)
	f.request.TaskRef = "subject"
	g := f.grant(t)
	ctx := t.Context()
	binding, err := f.store.RequestTaskBinding(ctx, g, "provider", "store", "operator")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial"},
	} {
		if out, err := exec.CommandContext(ctx, "git", append([]string{"-C", g.SourceRoot}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("prepare fixture git source: %v\n%s", err, out)
		}
	}
	base := f.config.Layout.Workspaces()
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		SourceRoot: g.SourceRoot, BaseDir: base,
		Lease: &executor.ManagedWorktreeLease{Ref: g.Run.Lease, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Provision(ctx, executor.ProvisionOpts{RunID: g.Run.RunID, TaskID: g.TaskRef, Lease: g.Run.Lease}); err != nil {
		t.Fatal(err)
	}
	adhoclease.SettleFencedDrainForTest(t, f.store, g, binding)
	entries, err := executor.DiscoverManagedWorktrees(ctx, base, g.SourceRoot)
	if err != nil || len(entries) != 1 || entries[0].Err != nil || entries[0].Record == nil {
		t.Fatalf("discover retained workspace: %+v, %v", entries, err)
	}
	record := entries[0].Record
	if record.State != "ready" || record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Fatalf("fixture has workspace state %s/%s, want ready/recovery-unsettled", record.State, record.RecoveryDisposition)
	}
	a, err := adhoclease.OpenEffectAttachment(ctx, f.config.Path, f.config.Layout, f.config.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return f, a, *record
}

func TestSettledWorkspaceRefusesInconsistentStore(t *testing.T) {
	for _, name := range []string{"other-lease-undrained", "binding-reopened", "guard-present", "other-grant-unretired", "audit-refused"} {
		t.Run(name, func(t *testing.T) {
			f, a, record := settledWorkspaceFixture(t)
			next := f.grant(t)
			if err := f.store.Fence(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			if next.Run.RunID != record.RunID || next.Run.Lease.Token == record.LeaseToken {
				t.Fatal("fixture needs a second lease of the same run")
			}

			reclaim := func(t *testing.T) error {
				_, err := a.InspectWorkspaceRecovery(t.Context(), record)
				return err
			}
			discard := func(t *testing.T) error {
				return adhoclease.InspectWorkspaceDiscardForTest(t.Context(), a, record)
			}
			if err := reclaim(t); err != nil {
				t.Fatalf("consistent fixture fails reclaim verification: %v", err)
			}
			if err := discard(t); err != nil {
				t.Fatalf("consistent fixture fails discard verification: %v", err)
			}

			var statement string
			var args []any
			switch name {
			case "other-lease-undrained":
				statement = `INSERT INTO adhoc_execution_drains
					(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at)
					SELECT 'unobserved-execution',?,runner_pid,runner_start_identity,'unknown',?
					FROM adhoc_execution_drains WHERE lease_token=?`
				args = []any{next.Run.Lease.Token, timefmt.Format(time.Now().UTC()), record.LeaseToken}
			case "binding-reopened":
				statement = `UPDATE adhoc_task_bindings SET phase='held' WHERE lease_token=?`
				args = []any{record.LeaseToken}
			case "guard-present":
				statement = `UPDATE adhoc_binding_epochs SET guard_absent=0
					WHERE binding_id=(SELECT binding_id FROM adhoc_task_bindings WHERE lease_token=?)`
				args = []any{record.LeaseToken}
			case "other-grant-unretired":
				statement = `UPDATE adhoc_grants SET state='active' WHERE lease_token=?`
				args = []any{next.Run.Lease.Token}
			case "audit-refused":
				// Keep the receipt bytes. The stored state alone must disqualify them.
				statement = `UPDATE adhoc_operations SET state='refused' WHERE lease_token=? AND kind='reconcile'`
				args = []any{record.LeaseToken}
			}
			result, err := f.db.ExecContext(t.Context(), statement, args...)
			if err != nil {
				t.Fatal(err)
			}
			if rows, err := result.RowsAffected(); err != nil || rows != 1 {
				t.Fatalf("want exactly one inconsistent row, got %d: %v", rows, err)
			}

			t.Run("reclaim", func(t *testing.T) {
				if err := reclaim(t); err == nil {
					t.Fatal("reclaim accepted inconsistent settlement evidence")
				}
			})
			t.Run("discard", func(t *testing.T) {
				if err := discard(t); err == nil {
					t.Fatal("discard accepted inconsistent settlement evidence")
				}
			})
		})
	}
}
