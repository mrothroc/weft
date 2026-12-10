package executor

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

type allocatedRootObserver struct{ roots []string }

func (o *allocatedRootObserver) RegisterLeaseRoot(_ context.Context, root string, _ coreplugin.LeaseRootAuthority, _ coreplugin.LeaseRootCorrelation) (coreplugin.LeaseRootContext, func(), error) {
	o.roots = append(o.roots, root)
	return coreplugin.LeaseRootContext{}, func() {}, nil
}

func TestProvisionedRootAttestationWitness(t *testing.T) {
	for _, mode := range []WorkspaceMode{ModeTmpdir, ModeGitClone, ModeTarball} {
		t.Run(string(mode), func(t *testing.T) {
			observer := &allocatedRootObserver{}
			ctx := coreplugin.WithLeaseRootAuthority(coreplugin.WithLeaseRootRegistrar(t.Context(), observer), nil, coreplugin.LeaseRootCorrelation{})
			// Engine-controlled representations never carry the allocation witness.
			for _, fake := range []*Workspace{{RootDir: t.TempDir(), Mode: mode, Metadata: map[string]any{"worker_created": true}}, {RootDir: t.TempDir(), Mode: mode}} {
				release, err := ObserveProvisionedRoot(ctx, fake)
				if err != nil {
					t.Fatal(err)
				}
				release()
			}
			if len(observer.roots) != 0 {
				t.Fatal("forged workspace observed")
			}
			var provider Provisioner
			opts := ProvisionOpts{TaskID: "attestation"}
			switch mode {
			case ModeTmpdir:
				provider = NewTmpdirProvisioner()
			case ModeGitClone:
				source := t.TempDir()
				for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "seed"}} {
					cmd := exec.Command("git", args...)
					cmd.Dir = source
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("git: %v %s", err, out)
					}
				}
				provider = &gitCloneProvisioner{}
				opts.RepoURL = source
			case ModeTarball:
				// Exercise the real allocation/extraction and post-population witness
				// without network access or weakening the production URI policy.
				var archive bytes.Buffer
				tw := tar.NewWriter(&archive)
				if err := tw.WriteHeader(&tar.Header{Name: "source.txt", Mode: 0600, Size: 4}); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write([]byte("seed")); err != nil {
					t.Fatal(err)
				}
				if err := tw.Close(); err != nil {
					t.Fatal(err)
				}
				opts.WorkspaceURI = "https://93.184.216.34/source.tar.gz"
				provider = &tarballProvisioner{policy: SecurityPolicy{AllowNetwork: true, EgressAllowlist: []string{"93.184.216.34"}}, populate: func(_ context.Context, _ string, dir string) error {
					return SafeTarExtract(bytes.NewReader(archive.Bytes()), dir)
				}}
			}
			ws, err := provider.Provision(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := provider.Cleanup(context.Background(), ws); err != nil {
					t.Error(err)
				}
			}()
			release, err := ObserveProvisionedRoot(ctx, ws)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if len(observer.roots) != 1 || observer.roots[0] != ws.RootDir {
				t.Fatalf("wrong allocation observed: %v", observer.roots)
			}
			if ws.ManagedIdentity != nil {
				t.Fatal("ephemeral attestation fabricated managed identity")
			}
			if mode == ModeTarball {
				if data, err := os.ReadFile(filepath.Join(ws.RootDir, "source.txt")); err != nil || string(data) != "seed" {
					t.Fatalf("tar population: %q %v", data, err)
				}
			}
		})
	}
}
