package recoverytest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// discardRefusalNextCommand builds the exact command-recovery-discard-prints
// next command for the cases these tests assert, independently of production
// rendering.
func discardRefusalNextCommand(t *testing.T, f *recoveryCommandFixture, record executor.WorktreeRecord, digest, code string) string {
	t.Helper()
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	runtimeDir := os.Getenv("WEFT_RUNTIME_DIR")
	prefix := ""
	if runtimeDir != "" {
		prefix = "WEFT_RUNTIME_DIR=" + quote(runtimeDir) + " "
	}
	switch code {
	case adhoclease.WorkspaceDiscardUseReclaim:
		return prefix + "weft workspace recovery-reclaim " + record.WorkspaceID + " --root " + quote(f.source) + " --expected-record " + digest + " --discard"
	case adhoclease.WorkspaceDiscardCompletedRun, adhoclease.WorkspaceDiscardDrainUnproven, adhoclease.WorkspaceDiscardUnsettledIneligible, adhoclease.WorkspaceRemovalUnresolved:
		return prefix + "weft workspace recovery-list --root " + quote(f.source)
	default:
		return ""
	}
}

func requireWorkspaceDiscardRefusal(t *testing.T, f *recoveryCommandFixture, record executor.WorktreeRecord, digest, code string) {
	t.Helper()
	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "fixture discard reason")
	if err == nil {
		t.Fatalf("discard accepted a %s workspace", code)
	}
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("discard error is not a typed refusal: %v", err)
	}
	if refusal.Code != code {
		t.Fatalf("refusal code = %q, want %q", refusal.Code, code)
	}
	if !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("typed refusal no longer satisfies ErrConflict: %v", err)
	}
	if !strings.Contains(err.Error(), code) {
		t.Fatalf("message lacks the refusal code %q: %v", code, err)
	}
	if !strings.Contains(err.Error(), refusal.Reason) {
		t.Fatalf("message lacks the refusal reason: %v", err)
	}
	wantNext := discardRefusalNextCommand(t, f, record, digest, code)
	if wantNext == "" {
		if !strings.Contains(err.Error(), "No supported command removes this workspace yet") {
			t.Fatalf("message lacks the no-supported-command sentence: %v", err)
		}
	} else if !strings.Contains(err.Error(), wantNext) {
		t.Fatalf("message lacks next command %q: %v", wantNext, err)
	}
	if _, statErr := os.Stat(record.RootDir); statErr != nil {
		t.Fatalf("refusal removed or lost the workspace tree: %v", statErr)
	}
}

// TestWorkspaceRecoveryDiscardRefusalCases pins one typed refusal per established
// refuse rule, reached through the same entry the CLI uses.
func TestWorkspaceRecoveryDiscardRefusalCases(t *testing.T) {
	for _, tc := range []struct {
		name, fault, code string
	}{
		{"use_reclaim", "", adhoclease.WorkspaceDiscardUseReclaim},
		{"completed_run_cleanup_ready", "terminal-complete-cleanup", adhoclease.WorkspaceDiscardCompletedRun},
		{"completed_run_recovery_unsettled", "terminal-complete", adhoclease.WorkspaceDiscardCompletedRun},
		{"recovered_drain_with_terminal", "drain-recovered-terminal", adhoclease.WorkspaceDiscardDrainUnproven},
		{"unsupported_disposition", "non-held", adhoclease.WorkspaceDiscardDispositionUnsupported},
		{"unsettled_ineligible", "terminal-fail", adhoclease.WorkspaceDiscardUnsettledIneligible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "refusal-run", tc.fault)
			requireWorkspaceDiscardRefusal(t, f, record, digest, tc.code)
			if !strings.Contains(clifixture.WorkspaceGit(t, f.source, "worktree", "list", "--porcelain"), record.RootDir) {
				t.Fatal("refusal lost the worktree registration")
			}
		})
	}
}

// TestWorkspaceRecoveryDiscardUncertainCause pins that an uncertain discard
// surfaces the wrapped cause instead of dropping it.
func TestWorkspaceRecoveryDiscardUncertainCause(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "uncertain-run", "inspection")
	// A read-only child prevents the post-boundary tree removal so the admitted
	// effect is left uncertain.
	blocked := filepath.Join(record.RootDir, "blocked")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "retained"), []byte("x"), 0600); err != nil { //nolint:gosec // G703: destination is inside this test's private t.TempDir fixture.
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "finish inspection")
	if err == nil {
		t.Fatal("discard unexpectedly succeeded despite the blocked removal")
	}
	if !strings.Contains(err.Error(), "is uncertain") {
		t.Fatalf("uncertain discard lost its state sentence: %v", err)
	}
	if !strings.Contains(err.Error(), "weft workspace recovery-list") {
		t.Fatalf("uncertain discard lost its next command: %v", err)
	}
	if !strings.Contains(err.Error(), "permission denied") && !strings.Contains(err.Error(), "blocked") && !strings.Contains(err.Error(), "git worktree remove") {
		t.Fatalf("uncertain discard dropped the underlying cause: %v", err)
	}
}

// failWorkspaceReclaim makes a reclaim's post-boundary tree removal fail, and
// asserts the first failure still carries the underlying cause. It leaves the
// reclaim's reconcile operation uncertain.
func failWorkspaceReclaim(t *testing.T, f *recoveryCommandFixture, record executor.WorktreeRecord, digest string) {
	t.Helper()
	blocked := filepath.Join(record.RootDir, "blocked")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "retained"), []byte("x"), 0600); err != nil { //nolint:gosec // G703: destination is inside this test's private t.TempDir fixture.
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
	if err == nil {
		t.Fatal("reclaim unexpectedly removed the blocked workspace")
	}
	if !strings.Contains(err.Error(), "permission denied") && !strings.Contains(err.Error(), "git worktree remove") && !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("first reclaim failure dropped the underlying cause: %v", err)
	}
}

// TestWorkspaceRecoveryRemovalUnresolved pins the typed refusal for a workspace
// whose earlier removal started and never finished.
func TestWorkspaceRecoveryRemovalUnresolved(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	installRecoveryHoldProvider(t, f.source, "", "", "")
	record, digest := f.workspace(t, "removal-unresolved-run", "")
	failWorkspaceReclaim(t, f, record, digest)

	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("second reclaim is not a typed refusal: %v", err)
	}
	if refusal.Code != adhoclease.WorkspaceRemovalUnresolved {
		t.Fatalf("second reclaim code = %q, want %q", refusal.Code, adhoclease.WorkspaceRemovalUnresolved)
	}
	if !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("typed refusal no longer satisfies ErrConflict: %v", err)
	}
	if !strings.Contains(err.Error(), "workspace recovery refused: ") || !strings.Contains(err.Error(), "weft workspace recovery-list") {
		t.Fatalf("second reclaim message is incomplete: %v", err)
	}
	if !strings.Contains(refusal.Reason, "operation ") || !strings.Contains(refusal.Reason, "is uncertain") {
		t.Fatalf("reason lacks the operation id and state: %q", refusal.Reason)
	}
	if strings.Contains(err.Error(), "ad hoc authority conflict") {
		t.Fatalf("second reclaim showed the bare conflict: %v", err)
	}

	row := settledWorkspaceListRow(t, f.source, record.WorkspaceID)
	if row.DiscardRefusal != adhoclease.WorkspaceRemovalUnresolved {
		t.Fatalf("list row code = %q, want %q: %+v", row.DiscardRefusal, adhoclease.WorkspaceRemovalUnresolved, row)
	}
	if row.Reason == "" || row.Reason == "ad hoc authority conflict" {
		t.Fatalf("list row reason is missing or bare: %+v", row)
	}
	if row.Reclaimable {
		t.Fatalf("removal-unresolved row must not be reclaimable: %+v", row)
	}

	_, derr := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "fixture discard reason")
	if !errors.As(derr, &refusal) || refusal.Code != adhoclease.WorkspaceRemovalUnresolved {
		t.Fatalf("recovery-discard = %v, want removal_unresolved", derr)
	}
	if strings.Contains(derr.Error(), "ad hoc authority conflict") {
		t.Fatalf("recovery-discard showed the bare conflict: %v", derr)
	}
	if _, statErr := os.Stat(filepath.Join(record.RootDir, "blocked")); statErr != nil {
		t.Fatalf("removal-unresolved lost the worktree tree: %v", statErr)
	}
}

// TestRecoveryListDispositionAgreesWithDiscard runs both commands over one
// fixture and asserts the list's verdict matches what discard actually does.
func TestRecoveryListDispositionAgreesWithDiscard(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	installRecoveryHoldProvider(t, f.source, "", "", "")
	type rowCase struct {
		workspaceID, wantCode string
		digest                string
		reclaimable           bool
	}
	rows := map[string]rowCase{}
	for _, tc := range []struct {
		name, fault, code string
		reclaimable       bool
	}{
		{"list-case1", "", adhoclease.WorkspaceDiscardUseReclaim, true},
		{"list-case2", "terminal-complete-cleanup", adhoclease.WorkspaceDiscardCompletedRun, false},
		{"list-case3", "drain-recovered-terminal", adhoclease.WorkspaceDiscardDrainUnproven, false},
		{"list-unsettled", "terminal-fail", adhoclease.WorkspaceDiscardUnsettledIneligible, false},
		{"list-inspection", "inspection", "", false},
		{"list-removal", "", adhoclease.WorkspaceRemovalUnresolved, false},
	} {
		record, digest := f.workspace(t, tc.name, tc.fault)
		if tc.name == "list-removal" {
			failWorkspaceReclaim(t, f, record, digest)
		}
		rows[record.WorkspaceID] = rowCase{workspaceID: record.WorkspaceID, wantCode: tc.code, digest: digest, reclaimable: tc.reclaimable}
	}
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Entries []workspaceRecoveryEntry
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("read recovery-list: %v\n%s", err, out)
	}
	listed := map[string]workspaceRecoveryEntry{}
	for _, entry := range list.Entries {
		listed[entry.WorkspaceID] = entry
	}
	for _, tc := range rows {
		row, ok := listed[tc.workspaceID]
		if !ok {
			t.Fatalf("workspace %s missing from recovery-list: %s", tc.workspaceID, out)
		}
		if row.Reclaimable != tc.reclaimable {
			t.Errorf("list reclaimable = %t, want %t: %+v", row.Reclaimable, tc.reclaimable, row)
		}
		_, derr := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), tc.workspaceID, "--root", f.source, "--expected-record", tc.digest, "--reason", "fixture discard reason")
		switch tc.wantCode {
		case "":
			if row.DiscardRefusal != "" {
				t.Errorf("list claims refusal %q but discard should accept: %+v", row.DiscardRefusal, row)
			}
			if derr != nil {
				t.Errorf("discard unexpectedly refused a listed-acceptable workspace: %v", derr)
			}
		default:
			if row.DiscardRefusal != tc.wantCode {
				t.Errorf("list refusal = %q, want %q: %+v", row.DiscardRefusal, tc.wantCode, row)
			}
			if tc.reclaimable {
				if row.Reason != "" {
					t.Errorf("reclaimable row must keep an empty reason: %+v", row)
				}
			} else if row.Reason == "" || row.Reason == "ad hoc authority conflict" {
				t.Errorf("list reason is missing or bare: %+v", row)
			}
			var refusal *adhoclease.WorkspaceDiscardRefusal
			if !errors.As(derr, &refusal) || refusal.Code != tc.wantCode {
				t.Errorf("discard refused with %v, want code %q", derr, tc.wantCode)
			}
		}
	}
}

func TestRecoveryListEmptyUnsettled(t *testing.T) {
	// Empty discard refuses while any Git clean or process filter is
	// configured, and a host-wide Git LFS install configures both.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f := newRecoveryCommandFixture(t)
	r, digest := f.workspace(t, "empty", "empty-fail")
	row := settledWorkspaceListRow(t, f.source, r.WorkspaceID)
	if row.InventoryStatus != "complete" || row.EffectStatus != "unchanged" || !row.Discardable || row.Reclaimable || row.DiscardRefusal != "" || row.RecordDigest != digest {
		t.Fatalf("empty: %+v", row)
	}
	path := filepath.Join(r.RootDir, "notes")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	requireWorkspaceDiscardRefusal(t, f, r, digest, adhoclease.WorkspaceDiscardUnsettledIneligible)
	row = settledWorkspaceListRow(t, f.source, r.WorkspaceID)
	if row.Discardable || row.Reclaimable || row.DiscardRefusal != adhoclease.WorkspaceDiscardUnsettledIneligible {
		t.Fatalf("dirty: %+v", row)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), r.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "empty checkout")
	var result adhoclease.WorkspaceDiscardResult
	_, body, _ := strings.Cut(out, "\n")
	if err != nil || json.Unmarshal([]byte(body), &result) != nil || !result.Discarded || result.Receipt.OperationID == "" {
		t.Fatalf("discard %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Dir(r.RootDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("slot survived")
	}
}
