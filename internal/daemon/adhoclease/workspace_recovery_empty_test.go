//go:build darwin || linux

package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/testutil/recoveryfixture"
)

func emptyFailure(t *testing.T, fault string) (*recoveryfixture.Fixture, *adhoclease.EffectAttachment, executor.WorktreeRecord, adhoclease.WorkspaceDiscardRequest) {
	t.Helper()
	// Empty discard refuses while any Git clean or process filter is
	// configured, and a host-wide Git LFS install configures both.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f := recoveryfixture.New(t, admissionstore.New, nil)
	r, digest := f.Workspace(t, "empty", fault)
	entries, err := executor.InspectManagedWorktrees(t.Context(), f.Layout.Workspaces(), f.Source)
	if err != nil || len(entries) != 1 || entries[0].Err != nil || !r.Equal(entries[0].Record) ||
		r.ExternalEffect == nil || r.ExternalEffect.Status != "unchanged" || r.RecoveryDisposition != executor.WorktreeRecoveryUnsettled ||
		clifixture.WorkspaceGit(t, r.RootDir, "status", "--porcelain") != "" || clifixture.WorkspaceGit(t, r.RootDir, "rev-parse", "HEAD") != r.BaseCommit {
		t.Fatalf("invalid empty fixture: %v", err)
	}
	a, err := adhoclease.OpenEffectAttachment(t.Context(), filepath.Join(f.Source, ".weft", "daemon.db"), f.Layout, f.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return f, a, r, adhoclease.WorkspaceDiscardRequest{Source: f.Source, WorkspaceID: r.WorkspaceID, Digest: digest, Reason: "verified empty"}
}

func TestDiscardEmptyUnsettledWorkspace(t *testing.T) {
	f, a, r, req := emptyFailure(t, "empty-fail")
	result, err := a.DiscardInspectionWorkspace(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(r.RootDir)); !errors.Is(err, os.ErrNotExist) || !result.Discarded || !result.BranchRetained || clifixture.WorkspaceGit(t, f.Source, "rev-parse", r.Branch) != r.BaseCommit {
		t.Fatalf("discard failed: %+v %v", result, err)
	}
	if strings.Contains(clifixture.WorkspaceGit(t, f.Source, "worktree", "list", "--porcelain"), r.RootDir) {
		t.Fatal("discard left a registered checkout")
	}
	var payload string
	if err := f.SettledBindingDB(t).QueryRow("SELECT payload FROM adhoc_operations WHERE operation_id=? AND state='confirmed' AND kind='reconcile' AND lease_token=?", a.WorkspaceDiscardOperationID(r.WorkspaceID), r.LeaseToken).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"discard_inspection_workspace", req.Digest, req.Reason, "uid:", "empty_unsettled", r.BaseCommit, "terminal_operation_id", `"joined":1`, `"terminal_kind":"fail"`} {
		if !strings.Contains(payload, want) {
			t.Errorf("missing audit field %s", want)
		}
	}
	replay, err := a.DiscardInspectionWorkspace(t.Context(), req)
	if err != nil || !replay.Replayed || replay.Receipt != result.Receipt {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	req.Reason = "different reason"
	if _, err := a.DiscardInspectionWorkspace(t.Context(), req); !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("changed request: %v", err)
	}
}

func TestDiscardUnsettledWorkspaceWithWorkRefused(t *testing.T) {
	for _, kind := range []string{"unstaged", "staged", "commit", "empty-commit", "untracked", "ignored"} {
		t.Run(kind, func(t *testing.T) {
			f, a, r, req := emptyFailure(t, "empty-fail")
			git := func(args ...string) string { return clifixture.WorkspaceGit(t, r.RootDir, args...) }
			if err := a.InspectWorkspaceDiscard(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			name := "README"
			if kind == "untracked" || kind == "ignored" {
				name = "notes"
				git("config", "status.showUntrackedFiles", "no")
			}
			if kind == "ignored" {
				git("config", "core.excludesFile", filepath.Join(f.Source, "ignore"))
				if err := os.WriteFile(filepath.Join(f.Source, "ignore"), []byte("notes\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "empty-commit" {
				if err := os.WriteFile(filepath.Join(r.RootDir, name), []byte("work\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "staged" || kind == "commit" {
				git("add", "README")
			}
			if kind == "commit" || kind == "empty-commit" {
				git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "work")
			}
			status := git("status", "--porcelain", "--untracked-files=all")
			head, index := git("rev-parse", "HEAD"), git("write-tree")
			if kind == "untracked" && status != "?? notes" {
				t.Fatal(status)
			}
			if strings.Contains(kind, "commit") && (status != "" || head == r.BaseCommit) {
				t.Fatal("invalid committed fixture")
			}
			inspectErr := a.InspectWorkspaceDiscard(t.Context(), r)
			_, discardErr := a.DiscardInspectionWorkspace(t.Context(), req)
			for _, err := range []error{inspectErr, discardErr} {
				var refusal *adhoclease.WorkspaceDiscardRefusal
				if !errors.As(err, &refusal) || refusal.Code != adhoclease.WorkspaceDiscardUnsettledIneligible || !errors.Is(err, adhoclease.ErrConflict) {
					t.Fatalf("expected unsettled refusal, got %v", err)
				}
			}
			data, err := os.ReadFile(filepath.Join(r.RootDir, name))
			if err != nil || kind != "empty-commit" && string(data) != "work\n" ||
				git("rev-parse", "HEAD") != head || git("write-tree") != index || git("status", "--porcelain", "--untracked-files=all") != status {
				t.Fatal("lost work")
			}
			var count int
			if err := f.SettledBindingDB(t).QueryRow("SELECT count(*) FROM adhoc_operations WHERE operation_id=?", a.WorkspaceDiscardOperationID(r.WorkspaceID)).Scan(&count); err != nil || count != 0 {
				t.Fatal("unexpected discard intent", err)
			}
		})
	}
}

func TestEmptyDiscardProviderReceipt(t *testing.T) {
	for _, fault := range []string{"provider-empty-fail", "provider-empty-fail-refused"} {
		t.Run(fault, func(t *testing.T) {
			_, a, r, req := emptyFailure(t, fault)
			_, err := a.DiscardInspectionWorkspace(t.Context(), req)
			_, statErr := os.Stat(r.RootDir)
			if fault == "provider-empty-fail" {
				if err != nil || !os.IsNotExist(statErr) {
					t.Fatalf("accepted receipt: %v %v", err, statErr)
				}
			} else if err == nil || statErr != nil {
				t.Fatalf("refused receipt: %v %v", err, statErr)
			}
		})
	}
}

func TestEmptyDiscardRequiresJoinedLaunch(t *testing.T) {
	f, a, r, req := emptyFailure(t, "empty-fail")
	db := f.SettledBindingDB(t)
	for _, query := range []string{
		`UPDATE adhoc_execution_drains SET drain_receipt=json_set(drain_receipt,'$.joined',json('false'),'$.not_started',json('true')) WHERE lease_token=?`,
		`DELETE FROM adhoc_execution_drains WHERE lease_token=?`,
	} {
		result, err := db.Exec(query, r.LeaseToken)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatal("expected one drain", err)
		}
		if _, err := a.DiscardInspectionWorkspace(t.Context(), req); err == nil {
			t.Fatal("accepted unproven launch")
		}
		if _, err := os.Stat(r.RootDir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEmptyDiscardRefusesHostGitFilter(t *testing.T) {
	system := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(system, []byte("[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n\tprocess = git-lfs filter-process\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, a, r, req := emptyFailure(t, "empty-fail")
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	_, err := a.DiscardInspectionWorkspace(t.Context(), req)
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if !errors.As(err, &refusal) || refusal.Code != adhoclease.WorkspaceDiscardUnsettledIneligible {
		t.Fatalf("expected unsettled refusal, got %v", err)
	}
	if _, err := os.Stat(r.RootDir); err != nil {
		t.Fatal(err)
	}
}
