package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorktreeRecordV1HasNoLeaseIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, base := managedWorktreeFixture(t)
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "v1", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	historical, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := historical.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	}()
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a historical v1 record, rather than acquiring an unbound workspace.
	record.Version = 1
	record.ExternalEffect = nil
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	record, err = readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if ref, ok := record.LeaseReference(); ok || ref != (LeaseRef{}) {
		t.Fatalf("v1 granted lease identity: %v, %v", ref, ok)
	}
	if record.Version != 1 {
		t.Fatalf("historical record version=%d", record.Version)
	}
}

func TestWorktreeRecordV2RoundTripAndActivity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, repo, base := managedWorktreeFixture(t)
	now := time.Now().UTC()
	ref := LeaseRef{Token: "opaque-token", Generation: "opaque-generation"}
	prov, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: &ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: now}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := prov.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", TaskID: "bound", RepoURL: repo, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := prov.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	}()
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := canonicalWorktreePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	record.Version = 2
	record.ExternalEffect = nil
	record.RunID = ""
	ws.RunID = ""
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	if record.Version != 2 || record.TaskID != "bound" || record.SourceRoot != source || record.HeartbeatInterval != time.Second || !record.LastRenewalServerTime.Equal(now) || record.RecoveryDisposition != WorktreeRecoveryUnsettled {
		t.Fatalf("v2 record=%+v", record)
	}
	if got, ok := record.LeaseReference(); !ok || got != ref {
		t.Fatalf("lease identity=%v,%v", got, ok)
	}
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	again, err := readWorktreeRecord(path)
	if err != nil || !record.Equal(again) {
		t.Fatalf("round trip=%+v,%v", again, err)
	}
	recorder := prov.(WorkspaceRenewalRecorder)
	if err := recorder.RecordWorkspaceRenewal(context.Background(), ws, ref, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	again, err = readWorktreeRecord(path)
	if err != nil || !again.LastRenewalServerTime.Equal(now.Add(time.Second)) {
		t.Fatalf("rolling activity=%+v,%v", again, err)
	}
	for _, tc := range []struct {
		ref    LeaseRef
		anchor time.Time
	}{{LeaseRef{Token: ref.Token, Generation: "other"}, now.Add(2 * time.Second)}, {ref, now.Add(-time.Second)}, {ref, time.Time{}}} {
		if err := recorder.RecordWorkspaceRenewal(context.Background(), ws, tc.ref, tc.anchor); err == nil {
			t.Fatalf("accepted invalid activity: %v", tc)
		}
	}
	again, err = readWorktreeRecord(path)
	if err != nil || !again.LastRenewalServerTime.Equal(now.Add(time.Second)) {
		t.Fatalf("invalid update changed anchor: %+v,%v", again, err)
	}
}

func TestWorktreeRecordV2Quarantine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"future", "unknown-key-v2", "v1-with-lease-key"} {
		t.Run(name, func(t *testing.T) {
			p, repo, base := managedWorktreeFixture(t)
			ref := managedTestLease().Ref
			if name != "v1-with-lease-key" {
				ref = LeaseRef{Token: "token", Generation: "generation"}
				prov, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: &ManagedWorktreeLease{Ref: LeaseRef{Token: "token", Generation: "generation"}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
				if err != nil {
					t.Fatal(err)
				}
				p = prov.(*managedWorktreeProvisioner)
			}
			ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", TaskID: "schema", RepoURL: repo, Lease: ref})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if name == "v1-with-lease-key" {
				record, err := readWorktreeRecord(path)
				if err != nil {
					t.Fatal(err)
				}
				record.Version = 1
				record.ExternalEffect = nil
				data, err = json.Marshal(record.legacy())
				if err != nil {
					t.Fatal(err)
				}
			}
			fields := map[string]any{}
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			// Preserve the historical v2 wire fixture despite new v3 allocation.
			fields["version"] = 2
			delete(fields, "run_id")
			switch name {
			case "future":
				fields["version"] = WorktreeRecordVersion + 1
			case "unknown-key-v2":
				fields["unknown_policy"] = "ignore"
			case "v1-with-lease-key":
				fields["lease_token"] = "invented"
			}
			data, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := p.Cleanup(context.Background(), ws); err == nil || !strings.Contains(err.Error(), "quarantin") {
				t.Fatalf("Cleanup=%v", err)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatalf("quarantine removed root: %v", err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), worktreeQuarantineFileName)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
