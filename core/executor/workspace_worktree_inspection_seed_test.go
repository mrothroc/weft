package executor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Mirrors the detached runtime inspection seeder: it allocates a NEW bound
// workspace and then retains it for inspection, rather than loading v1/v2.
func TestRuntimeInspectionSeedCreatesBoundV3Record(t *testing.T) {
	_, repo, base := managedWorktreeFixture(t)
	ref := LeaseRef{Token: "runtime-inspection-fixture", Generation: "1"}
	anchor := time.Now().UTC().Add(-time.Hour)
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{
		BaseDir: base, SourceRoot: repo,
		Lease: &ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: anchor},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := ProvisionOpts{TaskID: "runtime-inspection-fixture", Lease: ref}
	// The original seeder omitted the new-allocation run label. Refusal here
	// must remain: legacy compatibility is record read/recovery, not permission
	// to create a new v3 record with unresolved run identity.
	if missing, err := p.Provision(t.Context(), opts); missing != nil || err == nil || !strings.Contains(err.Error(), "requires a run ID") {
		t.Fatalf("new v3 allocation accepted missing run identity: workspace=%+v err=%v", missing, err)
	}
	opts.RunID = "runtime-inspection-run"
	ws, err := p.Provision(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	if err := p.(WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	if record.Version != WorktreeRecordVersion || record.RunID != opts.RunID || record.TaskID != opts.TaskID || record.LeaseToken != ref.Token || record.LeaseGeneration != ref.Generation || record.RecoveryDisposition != WorktreeInspectionOnly || !record.LastRenewalServerTime.Equal(anchor) {
		t.Fatalf("inspection seed identity/disposition changed: %+v", record)
	}
}
