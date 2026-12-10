package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validWorktreeRecord builds a record whose shape the closed reader accepts for
// the given schema version, with lease evidence from v2 and run identity from v3.
func validWorktreeRecord(version int) WorktreeRecord {
	id := strings.Repeat("a", 32)
	record := WorktreeRecord{
		Version:     version,
		WorkspaceID: id,
		RootDir:     "/tmp/weft/workspace",
		CommonDir:   "/tmp/weft/common",
		BaseCommit:  strings.Repeat("b", 40),
		Branch:      "weft/lease/" + id,
		CreatedAt:   time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC),
		State:       worktreeRecordReady,
	}
	if version >= 2 {
		record.LeaseToken = "opaque-token"
		record.LeaseGeneration = "opaque-generation"
		record.TaskID = "opaque-task"
		record.SourceRoot = "/tmp/weft/source"
		record.HeartbeatInterval = time.Second
		record.LastRenewalServerTime = time.Date(2024, time.January, 1, 0, 0, 1, 0, time.UTC)
		record.RecoveryDisposition = WorktreeInspectionOnly
	}
	if version >= 3 {
		record.RunID = "opaque-run"
	}
	if version >= 4 {
		record.ExternalEffect = &ExternalEffectRecord{Scope: ExternalEffectScope, Status: "unstarted"}
	}
	return record
}

func TestWriteWorktreeRecordRejectsUnknownVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
	}{
		{"zero", 0},
		{"future", WorktreeRecordVersion + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), worktreeRecordFileName)
			record := validWorktreeRecord(WorktreeRecordVersion)
			record.Version = tc.version
			err := writeWorktreeRecord(path, record)
			if !errors.Is(err, errWorktreeRecordVersion) {
				t.Fatalf("writeWorktreeRecord(version=%d) = %v, want errWorktreeRecordVersion", tc.version, err)
			}
			if !strings.Contains(err.Error(), "unsupported workspace record version") {
				t.Fatalf("writeWorktreeRecord(version=%d) = %v, want unsupported version context", tc.version, err)
			}
			if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
				t.Fatalf("writeWorktreeRecord(version=%d) wrote %s: %v", tc.version, path, statErr)
			}
		})
	}
}

func TestWriteWorktreeRecordSupportedVersionsRoundTrip(t *testing.T) {
	for version := 1; version <= WorktreeRecordVersion; version++ {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), worktreeRecordFileName)
			want := validWorktreeRecord(version)
			if err := writeWorktreeRecord(path, want); err != nil {
				t.Fatalf("writeWorktreeRecord(version=%d) = %v", version, err)
			}
			got, err := readWorktreeRecord(path)
			if err != nil {
				t.Fatalf("readWorktreeRecord(version=%d) = %v", version, err)
			}
			if !got.Equal(&want) {
				t.Fatalf("version %d round trip = %+v, want %+v", version, *got, want)
			}
		})
	}
}

func TestWorktreeRecordV8FleetPublicationRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), worktreeRecordFileName)
	want := validWorktreeRecord(WorktreeRecordVersion)
	run := fleetGitTestBinding()
	want.RunID, want.LeaseToken, want.LeaseGeneration = run.RunID, run.Lease.Token, run.Lease.Generation
	intent := &fleetPublicationIntent{
		Run: run, Descriptor: fleetGitTestDescriptor(want.BaseCommit),
		HeadOID: strings.Repeat("c", 40), BaseOID: want.BaseCommit,
		EndpointDigest: strings.Repeat("d", 64), CreateReceipt: true, DrainProven: true,
	}
	result := intent.result()
	intent.Declared = &result
	want.FleetPublication, want.FleetRetentionReason = intent, fleetTerminalUnconfirmed
	if err := writeWorktreeRecord(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FleetPublication.Run.Equal(run) {
		t.Fatal("fleet run binding changed on round trip")
	}
	want.FleetPublication.Run = got.FleetPublication.Run // Compare time instants above.
	if !got.Equal(&want) {
		t.Fatal("v8 fleet publication record changed on round trip")
	}

	t.Run("v7_rejects_fleet_fields", func(t *testing.T) {
		legacy := want
		legacy.Version = worktreeRecordLeaseBranchVersion
		if err := writeWorktreeJSON(path, legacy); err != nil {
			t.Fatal(err)
		}
		if _, err := readWorktreeRecord(path); err == nil {
			t.Fatal("closed v7 decoder accepted v8 fields")
		}
	})
	t.Run("declared_result_requires_receipt", func(t *testing.T) {
		intent.CreateReceipt = false
		if err := writeWorktreeJSON(path, want); err != nil {
			t.Fatal(err)
		}
		if _, err := readWorktreeRecord(path); err == nil {
			t.Fatal("v8 decoder accepted declared output without same-operation evidence")
		}
	})
}

func TestWorktreeRecordV6PreservesEntryClosure(t *testing.T) {
	path := filepath.Join(t.TempDir(), worktreeRecordFileName)
	want := validWorktreeRecord(6)
	ref, _ := want.LeaseReference()
	want.EntryClosed, want.OwnerVerifiedPreEntry = true, &ref
	if err := writeWorktreeRecord(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(&want) || !got.PreEntryDiscardVerified() {
		t.Fatal("v6 entry closure no longer decodes as an owner-verified proof")
	}
}
