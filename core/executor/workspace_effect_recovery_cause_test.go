package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWorktreeRecoveryCauseDowngradeQuarantinesRecord(t *testing.T) {
	_, ws := resultFixture(t)
	dir := filepath.Dir(ws.RootDir)
	path := filepath.Join(dir, worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	record.RecoveryCause = "evidence_unavailable"
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, refuse := readWorktreeRecordAtMost(path, 5)
	if !errors.Is(refuse, errWorktreeRecordVersion) {
		t.Fatalf("previous reader did not refuse the record version: %v", refuse)
	}
	if err := quarantineWorktreeRecord(dir, refuse); !errors.Is(err, errWorktreeRecordVersion) {
		t.Fatalf("quarantine lost the unsupported-version reason: %v", err)
	}
	saved, err := filepath.Glob(path + ".quarantine-*")
	if err != nil || len(saved) != 1 {
		t.Fatalf("quarantine did not retain the record: %v", err)
	}
	quarantined, err := os.ReadFile(saved[0])
	if err != nil || !bytes.Equal(quarantined, raw) {
		t.Fatalf("quarantine changed the record: %v", err)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("quarantine did not retain the tree")
	}
	worktreeCharacterizationGit(t, ws.RootDir, "show-ref", "--verify", "refs/heads/"+record.Branch)
}

func TestWorktreeRecoveryCauseSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, worktreeRecordFileName)
	owner := validWorktreeRecord(5)
	var wire map[string]any
	raw, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	wire["recovery_cause"] = "evidence_write_failed"
	if err := writeWorktreeJSON(path, wire); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorktreeRecord(path); err == nil {
		t.Fatal("historical schema accepted new recovery evidence")
	}
	wire["version"] = 6
	if err := writeWorktreeJSON(path, wire); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorktreeRecord(path); err != nil {
		t.Fatalf("current schema refused bounded recovery evidence: %v", err)
	}
	wire["recovery_cause"] = "unbounded description"
	if err := writeWorktreeJSON(path, wire); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorktreeRecord(path); err == nil {
		t.Fatal("current schema accepted an unbounded cause")
	}
}

func TestRecoveryFinalizerRecordsBoundedCause(t *testing.T) {
	for _, confirm := range []bool{true, false} {
		t.Run(map[bool]string{true: "confirmed", false: "unconfirmed"}[confirm], func(t *testing.T) {
			p, ws := resultFixture(t)
			lease := effectLease(ws)
			ctx := withEffectFixtureGrant(t.Context(), lease)
			if !confirm {
				ctx = WithManagedEntryCheck(ctx, func(context.Context) error { return errors.New("authority unavailable") })
			}
			reporter := &reportTestSource{}
			finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease, Source: reporter, Provisioner: p})
			finalizer.SetWorkspace(ws)
			cause := &ExternalEffectRecoveryError{Evidence: ExternalEffectEvidence{Reason: "evidence_write_failed"}, Err: errors.New("private detail")}
			_ = finalizer.finalizeEffectRecovery(ctx, cause, cause)
			if len(reporter.calls) != 1 || reporter.calls[0] != "escalate" {
				t.Fatalf("terminal report changed: %v", reporter.calls)
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Cause  string               `json:"recovery_cause"`
				Effect ExternalEffectRecord `json:"external_effect"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			want := ""
			if confirm {
				want = "evidence_write_failed"
			}
			if wire.Cause != want || wire.Effect.Status != "unstarted" {
				t.Fatalf("record cause=%q, effect=%q, want %q and unstarted", wire.Cause, wire.Effect.Status, want)
			}
		})
	}
}
