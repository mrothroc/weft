//go:build darwin || linux

package runtimepath

import (
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestManagedParkedStartOwner(t *testing.T) {
	base := t.TempDir()
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	owner := &ownedProvisioner{layout: Layout{Root: base}, provider: provider.(executor.LeaseWorkspaceProvisioner), registry: &ownerRegistrations{}}
	factory := ownScopedProvisioner(owner).(executor.ManagedStartProvisioner)
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: base, Branch: "refs/heads/weft/lease/" + strings.Repeat("a", 32), BaseCommit: strings.Repeat("b", 40), HeadCommit: strings.Repeat("c", 40)}
	next, err := factory.WithManagedStart(ref)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, ok := next.(struct {
		*ownedProvisioner
		executor.WorkspaceSnapshotWriter
	})
	if !ok || wrapped.registry != owner.registry || wrapped.layout.Root != base || wrapped.provider == owner.provider {
		t.Fatal("lost acquisition ownership")
	}
	if _, ok := next.(executor.WorkspaceSnapshotWriter); !ok {
		t.Fatal("lost snapshot capability")
	}
	if next.(interface{ ManagedWorktreeBase() string }).ManagedWorktreeBase() != owner.ManagedWorktreeBase() {
		t.Fatal("ownership base changed")
	}
	if _, err := next.(executor.ManagedStartProvisioner).WithManagedStart(ref); err == nil {
		t.Fatal("allowed second start")
	}
	if _, err := factory.WithManagedStart(ref); err != nil {
		t.Fatal("mutated original factory", err)
	}
}
