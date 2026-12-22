package recoverytest

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

func localRecoveryProject(t *testing.T) *recoveryCommandFixture {
	t.Helper()
	t.Setenv("WEFT_ADHOC_AUTHORITY_ROOT", filepath.Join(t.TempDir(), "authority"))
	f := newRecoveryCommandFixture(t)
	config := []byte(`{"plugins_disabled":["weft-sdlc-cloud"]}`)
	if err := os.WriteFile(filepath.Join(f.source, ".weft", "config.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	// Initialize the real provider store without warming recovery's cache.
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(t.TempDir(), "bootstrap"))
	cmd := exec.CommandContext(t.Context(), cliartifact.RequiredCLIExecutable(t),
		"-test.run=^TestAdhocEnrollProcess$", "--", "enroll-cli", "projects", "create", "--name", "probe")
	cmd.Dir = f.source
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bootstrap bundled store: %v", err)
	}
	var response struct {
		Meta struct {
			Serving plugin.ServingPluginIdentity `json:"serving_plugin"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(out, &response); err != nil || response.Meta.Serving.ID != "weft-local" || response.Meta.Serving.Origin != "bundled" {
		t.Fatalf("expected bundled weft-local: %v\n%s", err, out)
	}
	return f
}

func coldRecoveryCache(t *testing.T, base string) {
	t.Helper()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	root, err := plugin.BundledCacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a cold cache at %s: %v", root, err)
	}
}

func localRecoveryList(t *testing.T, source, id string) (workspaceRecoveryEntry, []workspaceRecoveryHold) {
	t.Helper()
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", source)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		State   string                   `json:"hold_scan"`
		Detail  string                   `json:"hold_scan_detail"`
		Entries []workspaceRecoveryEntry `json:"entries"`
		Holds   []workspaceRecoveryHold  `json:"held_executions"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.State != "complete" || result.Detail != "" || result.Holds == nil {
		t.Errorf("hold_scan=%s detail=%q holds=%v", result.State, result.Detail, result.Holds)
	}
	for _, row := range result.Entries {
		if row.WorkspaceID == id {
			return row, result.Holds
		}
	}
	t.Fatalf("missing workspace %s: %s", id, out)
	return workspaceRecoveryEntry{}, nil
}

func TestRecoveryReclaimWeftLocalHoldScanOpens(t *testing.T) {
	f := localRecoveryProject(t)
	r, digest := f.workspace(t, "target-run", "")
	sibling, _ := f.workspace(t, "sibling-run", "")
	coldRecoveryCache(t, "")
	row, holds := localRecoveryList(t, f.source, r.WorkspaceID)
	if len(holds) != 0 || !row.Reclaimable || row.Disposition != "recovery-unsettled" || row.RecordDigest != digest {
		t.Fatalf("unexpected recovery inventory: %+v holds=%v", row, holds)
	}
	// A successful list must not be required to prepare direct reclaim.
	coldRecoveryCache(t, filepath.Join(t.TempDir(), "reclaim"))
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), r.WorkspaceID,
		"--root", f.source, "--expected-record", row.RecordDigest, "--discard")
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		ID        string `json:"workspace_id"`
		Reclaimed bool   `json:"reclaimed"`
		Retained  bool   `json:"branch_retained"`
	}
	if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.ID != r.WorkspaceID || !receipt.Reclaimed || !receipt.Retained {
		t.Fatalf("unexpected receipt: %v %s", err, out)
	}
	if _, err := os.Lstat(filepath.Dir(r.RootDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace or metadata remains: %v", err)
	}
	if _, err := os.Stat(sibling.RootDir); err != nil {
		t.Error(err)
	}
	if tip := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+r.Branch); tip != r.BaseCommit {
		t.Errorf("branch moved to %s", tip)
	}
}

func TestRecoveryReclaimWeftLocalActiveHoldRefuses(t *testing.T) {
	f := localRecoveryProject(t)
	r, digest := f.workspace(t, "held-run", "")
	before, holds := localRecoveryList(t, f.source, r.WorkspaceID)
	if !before.Reclaimable || len(holds) != 0 || before.RecordDigest != digest {
		t.Fatalf("expected clear inventory before hold: %+v", before)
	}
	// A legacy hold without a saved grant still covers this run and task.
	db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO task_queue
		(id,task_id,task_spec,run_id,project_root,external_effect_recovery_state,external_effect_recovery_reason)
		VALUES ('held',?,'{}',?,?,'held','unsettled_invocation')`, r.TaskID, r.RunID, f.source)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	coldRecoveryCache(t, "")
	row, holds := localRecoveryList(t, f.source, r.WorkspaceID)
	if row.Reclaimable || row.Reason != "unsettled_invocation" || len(holds) != 1 ||
		holds[0].WorkspaceID != r.WorkspaceID || holds[0].InventoryReason != "matched_by_run_and_task" {
		t.Errorf("hold missing from inventory: %+v holds=%v", row, holds)
	}
	coldRecoveryCache(t, filepath.Join(t.TempDir(), "reclaim"))
	_, err = callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), r.WorkspaceID,
		"--root", f.source, "--expected-record", digest, "--discard")
	if err == nil || !strings.Contains(err.Error(), "provider external-effect hold (unsettled_invocation)") ||
		!strings.Contains(err.Error(), "weft workspace recovery-list") || !strings.Contains(err.Error(), "grant owner") {
		t.Errorf("expected hold and next step, got %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(r.RootDir, "retained-output")); err != nil || string(data) != strings.Repeat("x", 8192) {
		t.Errorf("retained output changed: %v", err)
	}
	after, holds := localRecoveryList(t, f.source, r.WorkspaceID)
	if after.RecordDigest != digest || len(holds) != 1 || after.Reason != "unsettled_invocation" {
		t.Errorf("record or hold changed: %+v holds=%v", after, holds)
	}
	if tip := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+r.Branch); tip != r.BaseCommit {
		t.Errorf("branch moved to %s", tip)
	}
}

func TestRecoveryReclaimWeftLocalMissingStoreRefuses(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	r, digest := f.workspace(t, "missing-store", "")
	coldRecoveryCache(t, "")
	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), r.WorkspaceID,
		"--root", f.source, "--expected-record", digest, "--discard")
	if err == nil || !strings.Contains(err.Error(), "provider hold scan unavailable") {
		t.Fatalf("expected unavailable provider refusal, got %v", err)
	}
	if _, err := os.Stat(r.RootDir); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(f.source, ".weft", "sdlc.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("inspection created a store: %v", err)
	}
}
