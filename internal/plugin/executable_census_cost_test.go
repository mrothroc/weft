package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestM0ExecutableCensusMemo(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = root.WriteFile("host", []byte("host image"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = root.WriteFile("candidate", []byte("foreign image"), 0700); err != nil {
		t.Fatal(err)
	}
	inventory, err := ObserveExecutableInventory(t.Context(), filepath.Join(root.Name(), "host"), filepath.Join(root.Name(), "missing-cache"))
	if err != nil {
		t.Fatal(err)
	}
	factory, ok := any(inventory).(interface {
		CensusMatcher() func(context.Context, string) (bool, error)
	})
	if !ok {
		t.Fatal("inventory has no per-census matcher; every process rehashes its executable")
	}
	match := factory.CensusMatcher()
	path := filepath.Join(root.Name(), "candidate")
	for range 3 {
		known, e := match(t.Context(), path)
		if e != nil || known {
			t.Fatalf("foreign: %v/%v", known, e)
		}
	}
	if err = root.WriteFile("candidate", []byte("host image"), 0700); err != nil {
		t.Fatal(err)
	}
	known, err := match(t.Context(), path)
	if err != nil || !known {
		t.Fatalf("changed executable reused foreign evidence: %v/%v", known, err)
	}
}

func TestM0ExecutableCensusReadsOncePerImage(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = root.WriteFile("host", []byte("host image"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = root.WriteFile("candidate", []byte("foreign image"), 0700); err != nil {
		t.Fatal(err)
	}
	inventory, err := ObserveExecutableInventory(t.Context(), filepath.Join(root.Name(), "host"), filepath.Join(root.Name(), "missing"))
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	match := inventory.censusMatcher(func(ctx context.Context, path string) (bool, error) { reads++; return inventory.Matches(ctx, path) })
	for range 50 {
		known, e := match(t.Context(), filepath.Join(root.Name(), "candidate"))
		if e != nil || known {
			t.Fatalf("match: %v/%v", known, e)
		}
	}
	if reads != 1 {
		t.Fatalf("50 process rows read the same image %d times; want 1", reads)
	}
	if err = root.WriteFile("candidate", []byte("host image"), 0700); err != nil {
		t.Fatal(err)
	}
	known, err := match(t.Context(), filepath.Join(root.Name(), "candidate"))
	if err != nil || !known || reads != 2 {
		t.Fatalf("changed image: known=%v reads=%d err=%v", known, reads, err)
	}
	fresh := inventory.censusMatcher(func(ctx context.Context, path string) (bool, error) { reads++; return inventory.Matches(ctx, path) })
	if _, err = fresh(t.Context(), filepath.Join(root.Name(), "candidate")); err != nil || reads != 3 {
		t.Fatalf("fresh census reused memo: reads=%d err=%v", reads, err)
	}
}

func TestM0ExecutableIdentityHashCounts(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"host", "copy"} {
		if err = root.WriteFile(name, []byte("captured image"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	host, copyPath := filepath.Join(root.Name(), "host"), filepath.Join(root.Name(), "copy")
	inventory, err := ObserveExecutableInventory(t.Context(), host, filepath.Join(root.Name(), "missing-cache"))
	if err != nil {
		t.Fatal(err)
	}
	hashes := map[string]int{}
	match := inventory.censusMatcher(func(ctx context.Context, path string) (bool, error) {
		return inventory.matches(ctx, path, func(ctx context.Context, path string) (string, error) {
			hashes[path]++
			return stableExecutableDigest(ctx, path)
		})
	})
	// Three process rows share the known device/inode. The fourth image is a
	// distinct inode whose content identity must be established before deciding.
	for _, path := range []string{host, host, host, copyPath} {
		known, e := match(t.Context(), path)
		if e != nil || !known {
			t.Fatalf("classification changed: %v/%v", known, e)
		}
	}
	if hashes[host] != 0 || hashes[copyPath] != 1 {
		t.Fatalf("hashes: known inode=%d undecidable inode=%d; want 0/1", hashes[host], hashes[copyPath])
	}
}
