package sqlite

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestWorkspaceRecoveryHoldsSymlinkRoot(t *testing.T) {
	for _, entry := range []string{"guarded_dispatch", "direct_enqueue"} {
		t.Run(entry, func(t *testing.T) {
			s := newTestStore(t)
			root, err := filepath.EvalSymlinks(s.projectRoot)
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "checkout")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}

			var runID string
			switch entry {
			case "guarded_dispatch":
				p := lifecycleFixtureForRoot(t, s, alias)
				_, raw, _ := openAcceptanceFixture(t, s, p)
				if _, err := s.SubmitDispatch(t.Context(), raw); err != nil {
					t.Fatal(err)
				}
				runID = p.Binding.RunID
			case "direct_enqueue":
				run := poolidentity.Admission()
				task := QueueTaskRecord{TaskID: "task", ProjectRoot: alias, AdmissionKey: poolidentity.Key(), Run: run, RawPayload: []byte(`{"required_engine":"codex"}`)}
				leaser := NewSQLiteTaskLeaser(s.db, "enqueuer", nil)
				if err := leaser.Enqueue(t.Context(), task); err != nil {
					t.Fatal(err)
				}
				runID = run.RunID
			}

			if _, err := s.db.ExecContext(t.Context(), `UPDATE task_queue SET external_effect_recovery_state='held',
				external_effect_recovery_reason='runtime_locator_unavailable' WHERE run_id=?`, runID); err != nil {
				t.Fatal(err)
			}
			for _, source := range []string{root, alias} {
				holds, err := s.ListWorkspaceRecoveryHolds(t.Context(), source)
				if err != nil {
					t.Fatal(err)
				}
				if len(holds) != 1 || holds[0].RunID != runID || holds[0].SourceRoot != root {
					t.Errorf("recovery listing from %q = %+v, want run %q with source root %q", source, holds, runID, root)
				}
			}
		})
	}
}

func TestWorkspaceRecoveryHoldsLegacyScope(t *testing.T) {
	s := newTestStore(t)
	root, err := filepath.EvalSymlinks(s.projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	alias := filepath.Join(other, "checkout")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, root string }{{"legacy", alias}, {"unscoped", ""}, {"other", other}} {
		if _, err := s.db.ExecContext(t.Context(), `INSERT INTO task_queue(id,task_id,task_spec,run_id,project_root,external_effect_recovery_state)
			VALUES (?, 'task', '{}', ?, ?, 'held')`, row.id, row.id, row.root); err != nil {
			t.Fatal(err)
		}
	}
	holds, err := s.ListWorkspaceRecoveryHolds(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != 2 || holds[0].RunID != "legacy" || holds[0].SourceRoot != alias || holds[1].RunID != "unscoped" {
		t.Fatalf("recovery listing = %+v, want legacy and unscoped holds", holds)
	}
}
