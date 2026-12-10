package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
)

func TestRebindLeaseTracksOnlyCommittedGrant(t *testing.T) {
	for _, outcome := range []string{"accepted", "stale-generation", "missing-checkpoint", "commit-refused"} {
		t.Run(outcome, func(t *testing.T) {
			store := newTestStore(t)
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			first := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", "/root", []string{"codex", "engine"})
			if err := first.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if err := first.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := first.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var originalExpiry string
			if err := store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, grant.RowID).Scan(&originalExpiry); err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
			checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
			if outcome != "missing-checkpoint" {
				if err := NewSQLiteCheckpointStore(store.DB()).SaveCheckpoint(t.Context(), checkpoint); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "commit-refused" {
				var enabled int
				if err := store.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&enabled); err != nil || enabled != 1 {
					t.Fatalf("foreign-key positive control: %d %v", enabled, err)
				}
				// The deferred violation allows both guarded writes, then rejects Commit.
				for _, ddl := range []string{
					`CREATE TABLE resume_commit_parent (id TEXT PRIMARY KEY)`,
					`CREATE TABLE resume_commit_child (parent TEXT REFERENCES resume_commit_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
					`CREATE TRIGGER resume_commit_refusal AFTER UPDATE OF lease_expires_at ON task_queue BEGIN INSERT INTO resume_commit_child(parent) VALUES ('missing'); END`,
				} {
					if _, err := store.DB().Exec(ddl); err != nil {
						t.Fatal(err)
					}
				}
			}
			resumed := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", "/root", []string{"codex", "engine"})
			if err := resumed.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			if outcome == "stale-generation" {
				ref.Generation = "2"
			}
			ack, binding, err := resumed.RebindLease(t.Context(), ref, "execution")
			resumed.mu.Lock()
			cached, present := resumed.activeRows[ref.Token]
			resumed.mu.Unlock()
			if outcome != "accepted" {
				if err == nil {
					t.Fatal("unconfirmed rebind admitted")
				}
				if present {
					t.Fatal("unconfirmed rebind cached a grant")
				}
				if outcome == "commit-refused" {
					var loss *executor.LeaseLostError
					if !errors.As(err, &loss) || loss.Err == nil || !strings.Contains(loss.Err.Error(), "FOREIGN KEY") {
						t.Fatalf("did not reach deferred commit refusal: %v", err)
					}
					// Read through the pool without fixture cleanup. The failed
					// transaction's writes must disappear with its connection.
					var expiry string
					if err := store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, ref.Token).Scan(&expiry); err != nil {
						t.Fatal(err)
					}
					if expiry != originalExpiry {
						t.Fatalf("failed rebind changed expiry: %q", expiry)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ack.Lease != ref || binding.TaskID != grant.TaskID {
				t.Fatalf("rebind identity: %+v %+v", ack, binding)
			}
			if !present || cached != ref.Generation {
				t.Fatalf("committed rebind not tracked: present=%v generation=%q, want %q", present, cached, ref.Generation)
			}
			// The unbound legacy receipt surface must now find the resumed grant too.
			if err := resumed.UpdateStatus(t.Context(), ref.Token, queueStatusCompleted); err != nil {
				t.Fatalf("tracked resumed completion refused: %v", err)
			}
		})
	}
}
