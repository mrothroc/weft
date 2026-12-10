package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/storepaths"
)

func TestGeneratorProtectedDestination(t *testing.T) {
	seed, err := os.ReadFile(schemaPath(t))
	if err != nil {
		t.Fatal(err)
	}
	seed = append(seed, []byte("\n\n")...)
	operation := func(path string) error { return Run([]string{"-out", path}) }
	for _, kind := range []string{"direct", "symlink", "hardlink", "disjoint"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "sdlc.db")
			path := target
			if kind == "disjoint" {
				path = filepath.Join(dir, "output.txt")
				target = path
			}
			fixture, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = fixture.Close() }()
			if err := fixture.WriteFile(filepath.Base(target), seed, 0600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink":
				path = filepath.Join(dir, "alias.txt")
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				path = filepath.Join(dir, "hard.txt")
				if err := os.Link(target, path); err != nil {
					t.Fatal(err)
				}
			}
			err = operation(path)
			after, readErr := os.ReadFile(target)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if kind == "disjoint" {
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Equal(after, seed) {
					t.Fatal("positive control did not write")
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), storepaths.ErrProtectedDestination.Error()) {
					t.Fatalf("generator protected destination accepted: %v", err)
				}
				if !bytes.Equal(after, seed) {
					t.Fatal("protected destination changed")
				}
			}
		})
	}
	// The shared owner rejects a leaf replaced between admission and open.
	t.Run("opened identity", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "output.txt")
		fixture, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = fixture.Close() }()
		if err := fixture.WriteFile(filepath.Base(path), seed, 0600); err != nil {
			t.Fatal(err)
		}
		checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = checked.Close() }()
		if err = os.Rename(path, filepath.Join(dir, "original.txt")); err != nil {
			t.Fatal(err)
		}
		if err = fixture.WriteFile(filepath.Base(path), seed, 0600); err != nil {
			t.Fatal(err)
		}
		f, err := checked.Root.OpenFile(checked.Name, os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err = checked.VerifyFile(f); err == nil || !strings.Contains(err.Error(), storepaths.ErrProtectedDestination.Error()) {
			t.Fatal("opened identity substitution accepted")
		}
	})
}
