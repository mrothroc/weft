package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// managedRecoveryScanFixture provisions one real managed slot and returns the
// locator inputs plus the key's group and slot paths, so sibling slots can be
// added without a second full provisioning. The key's own record is left intact
// and private-0700 like production.
func managedRecoveryScanFixture(t *testing.T) (base, source string, key ManagedEffectRecoveryKey, group, keySlot string) {
	t.Helper()
	_, ws := resultFixture(t)
	lease := effectLease(ws)
	base = filepath.Dir(filepath.Dir(filepath.Dir(ws.RootDir)))
	var err error
	source, err = filepath.EvalSymlinks(ws.RepoURL)
	if err != nil {
		t.Fatal(err)
	}
	key = ManagedEffectRecoveryKey{Lease: lease.Run.Lease, TaskID: lease.TaskID, RunID: lease.Run.RunID, Attempt: lease.Run.Attempt}
	keySlot = filepath.Dir(ws.RootDir)
	group = filepath.Dir(keySlot)
	return base, source, key, group, keySlot
}

// siblingSlot creates one other valid-id, owner-private slot directory without a
// record, modelling a concurrent acquisition before its header is written.
func siblingSlot(t *testing.T, group string) string {
	t.Helper()
	dir := filepath.Join(group, "0123456789abcdef0123456789abcdef")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFindManagedEffectRecoverySlotSkipsAbsentSiblingRecord(t *testing.T) {
	base, source, key, group, keySlot := managedRecoveryScanFixture(t)
	siblingSlot(t, group)
	slot, reason := LockManagedEffectRecovery(context.Background(), base, source, key)
	if slot == nil || reason != "" {
		t.Fatalf("absent sibling record poisoned lookup: slot=%v reason=%q", slot, reason)
	}
	defer slot.Close()
	if want := filepath.Join(keySlot, worktreeRecordFileName); slot.path != want {
		t.Fatalf("locked slot %q, want key slot %q", slot.path, want)
	}
}

func TestFindManagedEffectRecoverySlotReportsMissingKeyRecord(t *testing.T) {
	base, source, key, group, keySlot := managedRecoveryScanFixture(t)
	siblingSlot(t, group)
	if err := os.Remove(filepath.Join(keySlot, worktreeRecordFileName)); err != nil {
		t.Fatal(err)
	}
	slot, reason := LockManagedEffectRecovery(context.Background(), base, source, key)
	if slot != nil || reason != "record_missing" {
		t.Fatalf("absent key record reason=%q slot=%v, want record_missing", reason, slot)
	}
}

// Negative controls: only absence is skipped. A sibling that exists but is
// unreadable in any other way still fails the whole lookup closed.
func TestFindManagedEffectRecoverySlotKeepsUnreadableSiblingFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt func(t *testing.T, dir string)
	}{
		{"invalid_json", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, worktreeRecordFileName), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"permissive_directory", func(t *testing.T, dir string) {
			if err := os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, source, key, group, _ := managedRecoveryScanFixture(t)
			tc.corrupt(t, siblingSlot(t, group))
			slot, reason := LockManagedEffectRecovery(context.Background(), base, source, key)
			if slot != nil || reason != "record_unreadable" {
				t.Fatalf("%s sibling loosened lookup: slot=%v reason=%q", tc.name, slot, reason)
			}
		})
	}
}
