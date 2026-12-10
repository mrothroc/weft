//go:build darwin || linux

package runtimepath

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type ownerProvider struct {
	workspace              *executor.Workspace
	failure                error
	renewals, dispositions int
}

func (p *ownerProvider) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return p.workspace, p.failure
}
func (p *ownerProvider) Cleanup(context.Context, *executor.Workspace) error { return p.failure }
func (*ownerProvider) VerifiesTeardown()                                    {}
func (p *ownerProvider) ScopeManagedLease(executor.LeaseRef, time.Duration, time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	return p, nil
}
func (p *ownerProvider) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	p.renewals++
	return nil
}
func (p *ownerProvider) RecordWorkspaceDisposition(context.Context, *executor.Workspace, string) error {
	p.dispositions++
	return nil
}

func TestOwnedProvisionerPreservesScopedMethodsAndCleanup(t *testing.T) {
	layout, target := ownerTestLayout(t)
	provider := &ownerProvider{workspace: &executor.Workspace{RootDir: filepath.Join(layout.Root, filepath.FromSlash(target), "tree")}}
	wrapped := OwnManagedProvisioner(layout, provider)
	scoped, err := wrapped.ScopeManagedLease(executor.LeaseRef{Token: "opaque", Generation: "epoch"}, time.Second, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ws, err := scoped.Provision(ctx, executor.ProvisionOpts{})
	if err != nil {
		t.Fatal(err)
	}
	records, err := ReadOwners(layout)
	if err != nil || len(records) != 1 {
		t.Fatalf("records=%v err=%v", records, err)
	}
	if err := scoped.RecordWorkspaceRenewal(ctx, ws, executor.LeaseRef{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := scoped.RecordWorkspaceDisposition(ctx, ws, "retained"); err != nil {
		t.Fatal(err)
	}
	if provider.renewals != 1 || provider.dispositions != 1 {
		t.Fatal("lost delegated methods")
	}
	if err := scoped.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	records, err = ReadOwners(layout)
	if err != nil || len(records) != 0 {
		t.Fatalf("registration retained after cleanup: %v %v", records, err)
	}
}

func TestOwnedProvisionerRetainsPartialWorkspaceOnRegistrationFailure(t *testing.T) {
	layout, target := ownerTestLayout(t)
	if err := os.Symlink(t.TempDir(), layout.RuntimeOwners()); err != nil {
		t.Fatal(err)
	}
	original := errors.New("partial provisioning")
	ws := &executor.Workspace{RootDir: filepath.Join(layout.Root, filepath.FromSlash(target), "tree")}
	provider := &ownerProvider{workspace: ws, failure: original}
	got, err := OwnManagedProvisioner(layout, provider).Provision(context.Background(), executor.ProvisionOpts{})
	if got != ws || !errors.Is(err, original) {
		t.Fatalf("lost partial workspace/cause: %v %v", got, err)
	}
}

func TestOwnedProvisionerCleanupAcrossScopes(t *testing.T) {
	for _, through := range []string{"parent", "sibling"} {
		t.Run(through, func(t *testing.T) {
			layout, target := ownerTestLayout(t)
			provider := &ownerProvider{workspace: &executor.Workspace{RootDir: filepath.Join(layout.Root, filepath.FromSlash(target), "tree")}}
			parent := OwnManagedProvisioner(layout, provider)
			scoped, err := parent.ScopeManagedLease(executor.LeaseRef{Token: "first", Generation: "1"}, time.Second, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			ws, err := scoped.Provision(t.Context(), executor.ProvisionOpts{})
			if err != nil {
				t.Fatal(err)
			}
			cleanup := parent
			if through == "sibling" {
				cleanup, err = parent.ScopeManagedLease(executor.LeaseRef{Token: "second", Generation: "2"}, time.Second, time.Now())
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := cleanup.Cleanup(t.Context(), ws); err != nil {
				t.Fatal(err)
			}
			records, err := ReadOwners(layout)
			if err != nil || len(records) != 0 {
				t.Fatalf("cleanup through %s left stale registrations: %v %v", through, records, err)
			}
		})
	}
}

func TestOwnedProvisionerPreservesLegacyDefaultRootAlias(t *testing.T) {
	physical, target := ownerTestLayout(t)
	alias := filepath.Join(t.TempDir(), "default-runtime")
	if err := os.Symlink(physical.Root, alias); err != nil {
		t.Fatal(err)
	}
	legacy := Layout{Root: alias}
	provider := &ownerProvider{workspace: &executor.Workspace{RootDir: filepath.Join(physical.Root, filepath.FromSlash(target), "tree")}}
	observed := OwnManagedProvisioner(legacy, provider)
	ws, err := observed.Provision(t.Context(), executor.ProvisionOpts{})
	if err != nil {
		t.Fatal("metadata changed established managed-path normalization:", err)
	}
	records, err := ReadOwners(physical)
	if err != nil || len(records) != 1 {
		t.Fatalf("physical registration missing: %v %v", records, err)
	}
	if _, err := ReadOwners(legacy); err == nil {
		t.Fatal("read-only gate followed the legacy alias")
	}
	if err := observed.Cleanup(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
}
