package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestWorkspaceRecoveryReclaimRefusesProviderHeldEvidence(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	// This record has settled local effects and no recovery cause. With no
	// provider hold it is reclaimable through the existing attachment.
	r, digest := f.workspace(t, "provider-held-run", "")
	if r.ExternalEffectHeld() || r.RecoveryCause != "" {
		t.Fatal("fixture carries a local hold")
	}
	ref, ok := r.LeaseReference()
	if !ok {
		t.Fatal("fixture has no lease reference")
	}
	fingerprint, err := daemonproto.OutsideDecisionLeaseDigest("workspace_recovery", ref)
	if err != nil {
		t.Fatal(err)
	}
	installWorkspaceHoldReader(t, func(context.Context, string) (daemonproto.WorkspaceRecoveryHolds, error) {
		return daemonproto.WorkspaceRecoveryHolds{Holds: []daemonproto.WorkspaceRecoveryHold{{
			SourceRoot: f.source, RunID: r.RunID, TaskID: r.TaskID, LeaseGeneration: ref.Generation,
			LeaseFingerprint: fingerprint, Reason: "unsettled_invocation",
		}}}, nil
	})
	if _, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), r.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard"); err == nil || !strings.Contains(err.Error(), "provider external-effect hold") {
		t.Fatalf("expected an explicit provider hold refusal, got %v", err)
	}
	if _, err := os.Stat(r.RootDir); err != nil {
		t.Fatal(err)
	}
	cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+r.Branch)
}

func TestWorkspaceRecoveryUnavailableHoldScanDetail(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	installWorkspaceHoldReader(t, func(context.Context, string) (daemonproto.WorkspaceRecoveryHolds, error) {
		return daemonproto.WorkspaceRecoveryHolds{}, errors.New("private-diagnostic-canary")
	})
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		State  string `json:"hold_scan"`
		Detail string `json:"hold_scan_detail"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.State != "unavailable" || result.Detail != "could not read the selected provider's held executions" || strings.Contains(out, "private-diagnostic-canary") {
		t.Fatalf("expected safe unavailable-scan detail, got %+v", result)
	}
}

func TestWorkspaceRecoveryReclaimFailsClosedOnIncompleteHoldEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		read func(r executor.WorktreeRecord) (daemonproto.WorkspaceRecoveryHolds, error)
	}{
		{
			name: "hold_without_fingerprint",
			want: "provider external-effect hold (retirement_evidence_unreadable)",
			read: func(r executor.WorktreeRecord) (daemonproto.WorkspaceRecoveryHolds, error) {
				return daemonproto.WorkspaceRecoveryHolds{Holds: []daemonproto.WorkspaceRecoveryHold{
					{RunID: r.RunID, TaskID: r.TaskID, Reason: "retirement_evidence_unreadable"},
				}}, nil
			},
		},
		{
			name: "scan_unavailable",
			want: "could not read the selected provider's held executions",
			read: func(executor.WorktreeRecord) (daemonproto.WorkspaceRecoveryHolds, error) {
				return daemonproto.WorkspaceRecoveryHolds{}, errors.New("private-diagnostic-canary")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			r, digest := f.workspace(t, "reclaimable-run", "")
			installWorkspaceHoldReader(t, func(context.Context, string) (daemonproto.WorkspaceRecoveryHolds, error) {
				return tc.read(r)
			})
			_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), r.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-diagnostic-canary") {
				t.Fatalf("expected a safe reclaim refusal containing %q, got %v", tc.want, err)
			}
			if _, err := os.Stat(r.RootDir); err != nil {
				t.Fatal(err)
			}
			cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+r.Branch)
		})
	}
}

func installWorkspaceHoldReader(t *testing.T, read func(context.Context, string) (daemonproto.WorkspaceRecoveryHolds, error)) {
	t.Helper()
	prior := readWorkspaceRecoveryHolds
	t.Cleanup(func() { readWorkspaceRecoveryHolds = prior })
	readWorkspaceRecoveryHolds = func(ctx context.Context, source string, _ runtimepath.Inputs) (*daemonproto.WorkspaceRecoveryHolds, error) {
		result, err := read(ctx, source)
		return &result, err
	}
}

func TestWorkspaceRecoveryListsHistoricalAttempts(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	records := make([]executor.WorktreeRecord, 0, 2)
	for _, generation := range []string{"1", "2"} {
		ref := executor.LeaseRef{Token: "private-lease-canary", Generation: generation}
		p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
			SourceRoot: f.source, BaseDir: f.layout.Workspaces(),
			Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now()},
		})
		if err != nil {
			t.Fatal(err)
		}
		ws, err := p.Provision(t.Context(), executor.ProvisionOpts{RunID: "historical-run", Lease: ref})
		if err != nil {
			t.Fatal(err)
		}
		entries, err := executor.DiscoverManagedWorktrees(t.Context(), f.layout.Workspaces(), f.source)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Record != nil && entry.Record.WorkspaceID == ws.ID {
				records = append(records, *entry.Record)
			}
		}
	}
	if len(records) != 2 {
		t.Fatalf("fixture records = %d", len(records))
	}
	for i := range records {
		record := &records[i]
		record.EntryClosed = true
		record.RecoveryDisposition = executor.WorktreeInspectionOnly
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(record.RootDir), "record.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	unreadableSlot := filepath.Join(filepath.Dir(filepath.Dir(records[1].RootDir)), strings.Repeat("a", 32))
	if err := os.Mkdir(unreadableSlot, 0700); err != nil {
		t.Fatal(err)
	}
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		for _, want := range []string{record.RootDir, record.Branch, `"lease_generation":"` + record.LeaseGeneration + `"`} {
			if !strings.Contains(out, want) {
				t.Errorf("historical attempt missing %q", want)
			}
		}
	}
	for _, want := range []string{`"entry_closed":true`, `"external_effect_status":"unstarted"`, `"inventory_issue":"record_unreadable"`, `"inventory_status":"unresolved"`} {
		if !strings.Contains(out, want) {
			t.Errorf("listing missing %s", want)
		}
	}
	if strings.Contains(out, "private-lease-canary") {
		t.Fatal("listing exposed a bearer token")
	}
	if files, err := os.ReadDir(unreadableSlot); err != nil || len(files) != 0 {
		t.Fatalf("listing modified unreadable evidence: %v %v", files, err)
	}
	for _, record := range records {
		digest := executor.ManagedWorktreeRecordDigest(record)
		for _, command := range []struct {
			name  string
			flags []string
		}{
			{"recovery-reclaim", []string{"--discard"}},
			{"recovery-discard", []string{"--reason", "inspect fixture"}},
		} {
			args := append([]string{record.WorkspaceID, "--root", f.source, "--expected-record", digest}, command.flags...)
			if _, err := callRecoveryCommand(t, recoveryCommand(t, command.name), args...); err == nil {
				t.Errorf("%s accepted closed evidence", command.name)
			}
		}
		if _, err := os.Stat(record.RootDir); err != nil {
			t.Error(err)
		}
		cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch)
	}
}

func TestWorkspaceRecoveryShowsProviderHoldWithoutUsableRuntime(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	installWorkspaceHoldReader(t, func(_ context.Context, source string) (daemonproto.WorkspaceRecoveryHolds, error) {
		if source != f.source {
			t.Fatalf("hold query used unexpected source %q", source)
		}
		return daemonproto.WorkspaceRecoveryHolds{Holds: []daemonproto.WorkspaceRecoveryHold{
			{RunID: "unreadable-run", LeaseGeneration: "3", Reason: "runtime_locator_unavailable"},
		}}, nil
	})
	cmd := recoveryCommand(t, "recovery-list")
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetContext(t.Context())
	t.Cleanup(func() { cmd.SetOut(nil); cmd.SetContext(context.Background()) })
	if err := cmd.Flags().Set("root", f.source); err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.CaptureProcess()
	inputs.Paths.RuntimeDir = "relative-runtime-is-invalid"
	if err := runWorkspaceRecoveryList(cmd, nil, inputs); err != nil {
		t.Fatal(err)
	}
	var result struct {
		HoldScan string                  `json:"hold_scan"`
		Held     []workspaceRecoveryHold `json:"held_executions"`
		Gaps     []workspaceInventoryGap `json:"inventory_gaps"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.HoldScan != "complete" || len(result.Held) != 1 || result.Held[0].RunID != "unreadable-run" ||
		result.Held[0].Reason != "runtime_locator_unavailable" || result.Held[0].InventoryStatus != "unresolved" || len(result.Gaps) != 1 {
		t.Fatalf("inventory gap hid the provider hold: %s", &out)
	}
}

func TestWorkspaceRecoveryListSizeAgeStageAndPartial(t *testing.T) {
	cmd := recoveryCommand(t, "recovery-list")
	f := newRecoveryCommandFixture(t)
	installRecoveryHoldProvider(t, f.source, "", "", "")
	held, digest := f.workspace(t, "held-run", "")
	pool, _ := f.workspace(t, "pool-run", "pool")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "large"), make([]byte, 1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(held.RootDir, "external")); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"100000", "1"} {
		t.Run(limit, func(t *testing.T) {
			text, err := callRecoveryCommand(t, cmd, "--root", f.source, "--walk-limit", limit)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Source  string `json:"source"`
				Entries []struct {
					WorkspaceID string  `json:"workspace_id"`
					RunID       string  `json:"run_id"`
					Stage       string  `json:"stage"`
					Root        string  `json:"root"`
					Digest      string  `json:"record_digest"`
					Size        int64   `json:"allocated_bytes"`
					Age         float64 `json:"age_seconds"`
					Complete    bool    `json:"size_complete"`
					Reclaimable bool    `json:"reclaimable"`
				}
			}
			if err := json.Unmarshal([]byte(text), &result); err != nil {
				t.Fatal(text, err)
			}
			if result.Source != f.source {
				t.Errorf("listing lost source scope: %q", result.Source)
			}
			found, poolFound := false, false
			for _, entry := range result.Entries {
				if entry.WorkspaceID == held.WorkspaceID {
					found = true
					if entry.RunID != "held-run" || entry.Stage != "compose" || entry.Root != held.RootDir || entry.Digest != digest || entry.Age < 0 || !entry.Reclaimable {
						t.Errorf("incorrect held entry: %+v", entry)
					}
					if limit == "100000" && (!entry.Complete || entry.Size < 8192 || entry.Size >= 1024*1024) {
						t.Errorf("size followed symlink or omitted allocation: %+v", entry)
					}
					if limit == "1" && entry.Complete {
						t.Error("bounded traversal claimed a complete total")
					}
				}
				if entry.WorkspaceID == pool.WorkspaceID {
					poolFound = true
					if entry.Reclaimable {
						t.Error("pool entry offered host reclamation")
					}
				}
			}
			if !found || !poolFound {
				t.Fatalf("missing held/pool listing: %s", text)
			}
			t.Logf("fixture recovery-list: %s", text)
			if limit == "100000" {
				saveRecoveryExample(t, "recovery-list.json", text)
			} else {
				saveRecoveryExample(t, "recovery-list-partial.json", text)
			}
		})
	}
}

func TestWorkspaceRecoveryReclaimOneEntry(t *testing.T) {
	cmd := recoveryCommand(t, "recovery-reclaim")
	f := newRecoveryCommandFixture(t)
	installRecoveryHoldProvider(t, f.source, "", "", "")
	target, digest := f.workspace(t, "target-run", "")
	sibling, _ := f.workspace(t, "sibling-run", "")
	out, err := callRecoveryCommand(t, cmd, target.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target.RootDir); !os.IsNotExist(err) {
		t.Errorf("target still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(target.RootDir)); !os.IsNotExist(err) {
		t.Errorf("metadata not finalized: %v", err)
	}
	if _, err := os.Stat(sibling.RootDir); err != nil {
		t.Errorf("reclaimed sibling: %v", err)
	}
	if got := cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+target.Branch); got != target.BaseCommit {
		t.Errorf("retained branch lost: %s", got)
	}
	t.Logf("fixture recovery-reclaim: %s", out)
	saveRecoveryExample(t, "recovery-reclaim.json", out)
}

func TestWorkspaceRecoveryReclaimRefusals(t *testing.T) {
	cmd := recoveryCommand(t, "recovery-reclaim")
	for _, fault := range []string{"live", "pool", "non-held", "unknown", "stale", "no-discard"} {
		t.Run(fault, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			r, digest := f.workspace(t, "refusal-run", fault)
			if fault == "stale" {
				r.LastRenewalServerTime = r.LastRenewalServerTime.Add(time.Second)
				raw, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(r.RootDir), "record.json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{r.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard=true"}
			if fault == "no-discard" {
				args[len(args)-1] = "--discard=false"
			}
			if out, err := callRecoveryCommand(t, cmd, args...); err == nil {
				t.Fatalf("accepted %s reclamation: %s", fault, out)
			}
			if _, err := os.Stat(r.RootDir); err != nil {
				t.Fatalf("refused reclamation destroyed tree: %v", err)
			}
		})
	}
}
