package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPreEntryDiscardRequiresMatchingOwnerProof(t *testing.T) {
	for _, name := range []string{"unverified", "foreign_generation", "foreign_token", "matching"} {
		t.Run(name, func(t *testing.T) {
			record, source := inspectionOnlyRecord(t)
			record.EntryClosed = true
			path := filepath.Join(filepath.Dir(record.RootDir), worktreeRecordFileName)
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			ref, _ := record.LeaseReference()
			switch name {
			case "foreign_generation":
				ref.Generation += "0"
			case "foreign_token":
				ref.Token += "-foreign"
			}
			if name != "unverified" {
				proof, err := json.Marshal(ref)
				if err != nil {
					t.Fatal(err)
				}
				wire["owner_verified_pre_entry"] = proof
			}
			if err := writeWorktreeJSON(path, wire); err != nil {
				t.Fatal(err)
			}
			fresh, err := readWorktreeRecord(path)
			if err != nil {
				t.Fatalf("current record reader refused the proof field: %v", err)
			}
			_, err = InspectManagedWorktreeDiscard(t.Context(), *fresh)
			if name == "matching" {
				if err != nil {
					t.Fatalf("matching owner proof refused discard: %v", err)
				}
				_, err := readWorktreeRecordAtMost(path, 5)
				if !errors.Is(err, errWorktreeRecordVersion) {
					t.Fatalf("older reader admitted verified record: %v", err)
				}
				if err := quarantineWorktreeRecord(filepath.Dir(path), err); !errors.Is(err, errWorktreeRecordVersion) {
					t.Fatalf("older reader did not quarantine verified record: %v", err)
				}
			} else {
				if err == nil {
					t.Fatal("discard admitted a closed record without exact owner proof")
				}
				base := filepath.Dir(filepath.Dir(filepath.Dir(record.RootDir)))
				if err := RemoveManagedWorktreeTree(t.Context(), base, *fresh); err == nil {
					t.Fatal("locked removal bypassed the owner proof")
				}
			}
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatal("protected worktree was lost")
			}
			worktreeCharacterizationGit(t, source, "show-ref", "--verify", "refs/heads/"+record.Branch)
		})
	}
}

func TestRetirementClosureFencesWaitingWriter(t *testing.T) {
	p, ws := resultFixture(t)
	lease := effectLease(ws)
	ctx := withEffectFixtureGrant(t.Context(), lease)
	base := filepath.Dir(filepath.Dir(filepath.Dir(ws.RootDir)))
	// The locator refuses a non-canonical source, and the fixture repository
	// sits under the system temp directory, which is a symlink on some hosts.
	source, err := filepath.EvalSymlinks(ws.RepoURL)
	if err != nil {
		t.Fatal(err)
	}
	slot, gap := LockManagedEffectRecovery(ctx, base, source, ManagedEffectRecoveryKey{
		Lease: lease.Run.Lease, TaskID: lease.TaskID, RunID: lease.Run.RunID, Attempt: lease.Run.Attempt,
	})
	if slot == nil {
		t.Fatalf("could not lock ready record: %s", gap)
	}
	started := make(chan struct{})
	enteredMutation := make(chan struct{}, 1)
	finished := make(chan error, 1)
	go func() {
		close(started)
		finished <- updateEffectRecord(ctx, ctx, ws, lease.Run.Lease, func(r *WorktreeRecord) error {
			enteredMutation <- struct{}{}
			r.ExternalEffect.Status = "pending"
			return nil
		})
	}()
	<-started
	if gap := slot.AssessRetired(); gap != "" {
		slot.Close()
		<-finished
		t.Fatalf("could not close old writer: %s", gap)
	}
	// Model a later disposition writer changing the disposition without clearing
	// the sticky entry marker while the old entry writer still waits.
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err == nil {
		record.RecoveryDisposition = WorktreeRecoveryUnsettled
		err = writeWorktreeRecord(path, *record)
	}
	slot.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err == nil {
		t.Fatal("old writer passed a committed entry closure")
	}
	select {
	case <-enteredMutation:
		t.Fatal("old pending writer reached mutation after entry closed")
	default:
	}
	if err := p.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	record, err = readWorktreeRecord(path)
	if err != nil || !record.EntryClosed || record.ExternalEffect.Status != "unstarted" {
		t.Fatalf("waiting writer or disposition update changed closure: %v", err)
	}
}

func TestManagedDiscardPreservesEffectMaterial(t *testing.T) {
	for _, mode := range []string{"entry_closed", "recovery_cause"} {
		t.Run(mode, func(t *testing.T) {
			record, source := inspectionOnlyRecord(t)
			if _, err := InspectManagedWorktreeDiscard(t.Context(), record); err != nil {
				t.Fatalf("eligible control refused: %v", err)
			}
			record.EntryClosed = mode == "entry_closed"
			if mode == "recovery_cause" {
				record.RecoveryCause = "evidence_write_failed"
			}
			path := filepath.Join(filepath.Dir(record.RootDir), worktreeRecordFileName)
			if err := writeWorktreeRecord(path, record); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectManagedWorktreeDiscard(t.Context(), record); err == nil {
				t.Fatal("discard inspection admitted protected record")
			}
			base := filepath.Dir(filepath.Dir(filepath.Dir(record.RootDir)))
			if err := RemoveManagedWorktreeTree(context.Background(), base, record); err == nil {
				t.Fatal("locked removal admitted protected record")
			}
			for _, retained := range []string{record.RootDir, path} {
				if _, err := os.Stat(retained); err != nil {
					t.Fatal("discard lost retained material")
				}
			}
			worktreeCharacterizationGit(t, source, "show-ref", "--verify", "refs/heads/"+record.Branch)
		})
	}
}
