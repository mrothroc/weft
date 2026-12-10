//go:build darwin || linux

package adhoclease_test

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestEffectLockOwnerRegistersOnlyCreatorPair(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	before, err := runtimepath.ReadOwners(f.config.Layout)
	if err != nil || len(before) != 1 {
		t.Fatalf("lock creator not registered: %v %v", before, err)
	}
	record := before[0].Record
	if record.Owner.PID != os.Getpid() || len(record.Targets) != 1 || record.Targets[0].Kind != runtimepath.OwnerEffectLock {
		t.Fatalf("wrong lock creator: %+v", record)
	}
	path := filepath.Join(f.config.Layout.Root, filepath.FromSlash(record.Targets[0].Path))
	lock, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := os.Lstat(path + ".anchor")
	if err != nil || !os.SameFile(lock, anchor) {
		t.Fatalf("registration preceded verified anchor: %v", err)
	}
	op := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("registered effect refused: %v", err)
	}
	reopened, err := adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := os.Chmod(f.config.Layout.RuntimeOwners(), 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(f.config.Layout.RuntimeOwners(), 0700); err != nil {
			t.Error(err)
		}
	})
	if err := reopened.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.config.Layout.RuntimeOwners(), 0700); err != nil {
		t.Fatal(err)
	}
	after, err := runtimepath.ReadOwners(f.config.Layout)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("reopen rewrote creator evidence: %v %v", after, err)
	}
	called = false
	if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { called = true; return nil }); err == nil || called {
		t.Fatal("registration weakened fenced-grant refusal")
	}
}

func TestEffectLockOwnerFailureLeavesUnregisteredPairWithoutGrant(t *testing.T) {
	for _, orphan := range []string{"pair", "lock-only"} {
		t.Run(orphan, func(t *testing.T) {
			f := newFixture(t)
			directory := f.config.Layout.RuntimeOwners()
			if err := os.Mkdir(directory, 0755); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Acquire(t.Context(), f.request); err == nil {
				t.Fatal("registration failure admitted grant callback")
			} else if !regexp.MustCompile(regexp.QuoteMeta(directory)+`/[a-f0-9]{32}\.json`).MatchString(err.Error()) || !strings.Contains(err.Error(), "private and user-owned") {
				t.Fatalf("registration refusal lacks record path and cause: %v", err)
			}
			var count int
			if err := f.db.QueryRow("SELECT (SELECT count(*) FROM adhoc_grants) + (SELECT count(*) FROM adhoc_run_epochs)").Scan(&count); err != nil || count != 0 {
				t.Fatalf("grant or epoch callback ran: %d %v", count, err)
			}
			entries, err := os.ReadDir(f.config.Layout.AdhocEffectLocks())
			if err != nil || len(entries) != 2 {
				t.Fatalf("creation gap did not retain pair: %v %v", entries, err)
			}
			var lockPath string
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".lock") {
					lockPath = filepath.Join(f.config.Layout.AdhocEffectLocks(), entry.Name())
				}
			}
			lock, err := os.Lstat(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			anchor, err := os.Lstat(lockPath + ".anchor")
			if err != nil || !os.SameFile(lock, anchor) {
				t.Fatalf("failed publication changed native anchor: %v", err)
			}
			if orphan == "lock-only" {
				if err := os.Remove(lockPath + ".anchor"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(directory, 0700); err != nil {
				t.Fatal(err)
			}
			// This is the same orphan-pair state a crash before registration leaves.
			reopened, err := adhoclease.Open(t.Context(), f.config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := reopened.Close(); err != nil {
					t.Error(err)
				}
			}()
			if _, err := reopened.Acquire(t.Context(), f.request); err != nil {
				t.Fatal("orphan pair changed native acquisition behavior:", err)
			}
			records, err := runtimepath.ReadOwners(f.config.Layout)
			if err != nil || len(records) != 0 {
				t.Fatalf("reopen retroactively adopted orphan pair: %v %v", records, err)
			}
		})
	}
}

func TestEffectLockOwnerDoesNotMaskNativeAnchorRefusal(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	entries, err := os.ReadDir(f.config.Layout.AdhocEffectLocks())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".anchor") {
			path := filepath.Join(f.config.Layout.AdhocEffectLocks(), entry.Name())
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.store.Fence(t.Context(), g); err == nil || !strings.Contains(err.Error(), "inode changed") {
		t.Fatalf("native refusal changed: %v", err)
	}
}
