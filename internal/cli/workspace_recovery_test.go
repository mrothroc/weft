package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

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
