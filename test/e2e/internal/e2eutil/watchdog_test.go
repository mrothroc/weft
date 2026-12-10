package e2eutil

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestReapSetFromRegistry_DropsNormallyStoppedGroups is the safety test for
// recycled pgids: a daemon that t.Cleanup stopped normally early in a long e2e
// run stays recorded, and on a busy shared machine its pgid can be recycled by
// an unrelated process before a later -timeout kill. The watchdog must reap
// recorded-minus-unrecorded, so this asserts the SET COMPUTATION directly and
// never spawns or kills a real process.
func TestReapSetFromRegistry_DropsNormallyStoppedGroups(t *testing.T) {
	data := "4242\n4243\n"
	recorded, unrecorded := reapSetFromRegistry(data)
	if !reflect.DeepEqual(recorded, []int{4242, 4243}) {
		t.Fatalf("recorded = %v, want [4242 4243]", recorded)
	}
	if len(unrecorded) != 0 {
		t.Fatalf("unrecorded = %v, want none", unrecorded)
	}

	// 4242 was stopped normally; its group is tombstoned.
	data += "-4242\n"
	recorded, unrecorded = reapSetFromRegistry(data)
	if !reflect.DeepEqual(recorded, []int{4243}) {
		t.Fatalf("after tombstone recorded = %v, want only the live group [4243]", recorded)
	}
	if !reflect.DeepEqual(unrecorded, []int{4242}) {
		t.Fatalf("after tombstone unrecorded = %v, want [4242]", unrecorded)
	}
}

// TestReapSetFromRegistry_IgnoresMalformedAndUnsafeLines pins the pgid<=1 guard
// and blank-line handling: a pgid of 0 or 1 would target the caller or every
// process, and a garbage line must not be read as a group to kill.
func TestReapSetFromRegistry_IgnoresMalformedAndUnsafeLines(t *testing.T) {
	data := "\n1\n0\n-1\n-0\nnot-a-number\n5000\n"
	recorded, unrecorded := reapSetFromRegistry(data)
	if !reflect.DeepEqual(recorded, []int{5000}) {
		t.Fatalf("recorded = %v, want only [5000] (pgid<=1 and garbage must be ignored)", recorded)
	}
	if len(unrecorded) != 0 {
		t.Fatalf("unrecorded = %v, want none", unrecorded)
	}
}

// TestReapSetFromRegistry_RecycledPgidRecordedAgainIsReaped asserts the replay
// is ordered: a pgid stopped normally and then reused by a NEW daemon this run
// started must be reaped, not dropped by an earlier tombstone.
func TestReapSetFromRegistry_RecycledPgidRecordedAgainIsReaped(t *testing.T) {
	recorded, unrecorded := reapSetFromRegistry("7000\n-7000\n7000\n")
	if !reflect.DeepEqual(recorded, []int{7000}) {
		t.Fatalf("recorded = %v, want [7000] (the newest record is a live daemon)", recorded)
	}
	if len(unrecorded) != 0 {
		t.Fatalf("unrecorded = %v, want none", unrecorded)
	}
	recorded, unrecorded = reapSetFromRegistry("7000\n-7000\n")
	if len(recorded) != 0 || !reflect.DeepEqual(unrecorded, []int{7000}) {
		t.Fatalf("record then tombstone: recorded=%v unrecorded=%v, want none and [7000]", recorded, unrecorded)
	}
}

// TestRegistry_TombstoneRoundTrip drives the real append path with a registry
// file and no watchdog process: RecordDaemonGroup writes the id,
// UnrecordDaemonGroup writes the tombstone, and reapSetFromRegistry reads back
// the reduced set. It does not kill anything.
func TestRegistry_TombstoneRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon-groups")
	t.Setenv(daemonRegistryEnv, path)

	RecordDaemonGroup(9101)
	RecordDaemonGroup(9102)
	UnrecordDaemonGroup(9101)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry: %v", err)
	}
	recorded, _ := reapSetFromRegistry(string(data))
	if !reflect.DeepEqual(recorded, []int{9102}) {
		t.Fatalf("registry reap set = %v, want only the live group [9102]", recorded)
	}
}

// TestAppendRegistryLine_PanicsOnLiveRegistryFailure: a live registry that
// cannot be written must not read as recorded.
func TestAppendRegistryLine_PanicsOnLiveRegistryFailure(t *testing.T) {
	t.Setenv(daemonRegistryEnv, filepath.Join(t.TempDir(), "no-such-dir", "registry"))
	defer func() {
		if recover() == nil {
			t.Fatal("appendRegistryLine did not panic on an unwritable registry")
		}
	}()
	RecordDaemonGroup(1234)
}

// TestRecordDaemonGroup_NoOpWithoutWatchdog documents the one silent case: with
// no watchdog ever set up (no registry path in the environment), recording is a
// no-op — there is nothing to protect and no protection to lose.
func TestRecordDaemonGroup_NoOpWithoutWatchdog(t *testing.T) {
	t.Setenv(daemonRegistryEnv, "")
	RecordDaemonGroup(1234) // must not panic
}
