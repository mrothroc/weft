package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func privateTmpdirRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "allocations")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestTmpdirAllocationPath(t *testing.T) {
	root := privateTmpdirRoot(t)
	ref := LeaseRef{Token: "0b9f6d0e-8c1d-4c55-9a44-5bd0f5c6c111", Generation: "7"}
	got, err := TmpdirAllocationPath(root, ref)
	if err != nil {
		t.Fatal(err)
	}
	// A one-way digest of the token and generation: the lease token is private
	// acquisition material that a published workspace path must never carry.
	digest := sha256.Sum256([]byte("weft-tmpdir-allocation\x00" + ref.Token + "\x00" + ref.Generation))
	if want := filepath.Join(root, "weft-ws-"+hex.EncodeToString(digest[:])[:32]+"-g7"); got != want {
		t.Fatalf("allocation path = %q, want %q", got, want)
	}
	if strings.Contains(got, ref.Token) {
		t.Fatalf("allocation path %q carries the lease token", got)
	}
	other, err := TmpdirAllocationPath(root, LeaseRef{Token: ref.Token, Generation: "8"})
	if err != nil || other == got {
		t.Fatalf("a re-acquisition reuses the allocation: %q %v", other, err)
	}
	for name, tc := range map[string]struct {
		root string
		ref  LeaseRef
	}{
		"relative root":         {"allocations", ref},
		"unclean root":          {root + "/../allocations", ref},
		"empty root":            {"", ref},
		"empty token":           {root, LeaseRef{Generation: "1"}},
		"traversing token":      {root, LeaseRef{Token: "../escape", Generation: "1"}},
		"separator in token":    {root, LeaseRef{Token: "a/b", Generation: "1"}},
		"empty generation":      {root, LeaseRef{Token: "queue"}},
		"non-decimal":           {root, LeaseRef{Token: "queue", Generation: "x"}},
		"negative generation":   {root, LeaseRef{Token: "queue", Generation: "-1"}},
		"non-canonical decimal": {root, LeaseRef{Token: "queue", Generation: "01"}},
	} {
		t.Run(name, func(t *testing.T) {
			if path, err := TmpdirAllocationPath(tc.root, tc.ref); err == nil {
				t.Fatalf("accepted %q", path)
			}
		})
	}
}

func TestPrivateTmpdirProvisionerCreatesTheRecordedAllocation(t *testing.T) {
	root := privateTmpdirRoot(t)
	p, err := NewPrivateTmpdirProvisioner(root)
	if err != nil {
		t.Fatal(err)
	}
	ref := LeaseRef{Token: "queue-row", Generation: "3"}
	ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "task", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	want, err := TmpdirAllocationPath(root, ref)
	if err != nil {
		t.Fatal(err)
	}
	if ws.RootDir != filepath.Join(want, tmpdirCheckoutName) {
		t.Fatalf("checkout = %q, want under %q", ws.RootDir, want)
	}
	info, err := os.Lstat(want)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("allocation is not a private directory: %v, %v", info, err)
	}
	if err := p.Cleanup(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(want); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left the allocation: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("cleanup removed the private root: %v", err)
	}
}

// Only a held allocation stays: normal runs leave the shared root empty.
func TestPrivateTmpdirRootDoesNotGrowAcrossNormalRuns(t *testing.T) {
	root := privateTmpdirRoot(t)
	p, err := NewPrivateTmpdirProvisioner(root)
	if err != nil {
		t.Fatal(err)
	}
	for generation := 1; generation <= 5; generation++ {
		ref := LeaseRef{Token: "queue-row", Generation: strconv.Itoa(generation)}
		ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "task", Lease: ref})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws.RootDir, "output.txt"), []byte("work"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.Cleanup(t.Context(), ws); err != nil {
			t.Fatal(err)
		}
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatalf("root grew after run %d: %v, %v", generation, entries, err)
		}
	}
}

func TestPrivateTmpdirProvisionerRefusesAnOccupiedAllocation(t *testing.T) {
	ref := LeaseRef{Token: "queue-row", Generation: "3"}
	for name, occupy := range map[string]func(t *testing.T, path string) string{
		"existing directory": func(t *testing.T, path string) string {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(path, "retained")
			if err := os.WriteFile(marker, []byte("work"), 0600); err != nil {
				t.Fatal(err)
			}
			return marker
		},
		"symlink squat": func(t *testing.T, path string) string {
			target := t.TempDir()
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		},
		"dangling symlink": func(t *testing.T, path string) string {
			if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), path); err != nil {
				t.Fatal(err)
			}
			return path
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := privateTmpdirRoot(t)
			p, err := NewPrivateTmpdirProvisioner(root)
			if err != nil {
				t.Fatal(err)
			}
			path, err := TmpdirAllocationPath(root, ref)
			if err != nil {
				t.Fatal(err)
			}
			witness := occupy(t, path)
			before, _ := os.Lstat(witness)
			ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "task", Lease: ref})
			if err == nil || ws != nil {
				t.Fatalf("provisioned into an occupied allocation: %+v, %v", ws, err)
			}
			after, statErr := os.Lstat(witness)
			if statErr != nil || !os.SameFile(before, after) {
				t.Fatalf("refusal disturbed the occupant: %v", statErr)
			}
			entries, err := os.ReadDir(witnessDir(witness, path))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() == tmpdirCheckoutName || entry.Name() == tmpdirOriginMarker {
					t.Fatalf("refusal wrote %s into the occupant", entry.Name())
				}
			}
		})
	}
}

func witnessDir(witness, path string) string {
	if witness == path {
		return filepath.Dir(path)
	}
	if info, err := os.Lstat(witness); err == nil && info.IsDir() {
		return witness
	}
	return filepath.Dir(witness)
}

func TestPrivateTmpdirProvisionerRefusesUnboundOrMovedRoot(t *testing.T) {
	root := privateTmpdirRoot(t)
	p, err := NewPrivateTmpdirProvisioner(root)
	if err != nil {
		t.Fatal(err)
	}
	if ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "task"}); err == nil || ws != nil {
		t.Fatalf("provisioned without a lease: %+v, %v", ws, err)
	}
	moved := root + ".moved"
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "task", Lease: LeaseRef{Token: "queue", Generation: "1"}})
	if err == nil || ws != nil {
		t.Fatalf("provisioned under a replaced root: %+v, %v", ws, err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("replaced root received an allocation: %v", entries)
	}
}

func TestNewPrivateTmpdirProvisionerRefusesUnsafeRoot(t *testing.T) {
	parent := t.TempDir()
	open := filepath.Join(parent, "open")
	if err := os.Mkdir(open, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(privateTmpdirRoot(t), link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{
		"relative":   "allocations",
		"unclean":    parent + "/./open",
		"missing":    filepath.Join(parent, "missing"),
		"group open": open,
		"symlink":    link,
		"file":       file,
	} {
		t.Run(name, func(t *testing.T) {
			if p, err := NewPrivateTmpdirProvisioner(root); err == nil {
				t.Fatalf("accepted root %q: %+v", root, p)
			} else if !strings.Contains(err.Error(), "tmpdir allocation root") {
				t.Fatalf("refusal does not name the allocation root: %v", err)
			}
		})
	}
}
