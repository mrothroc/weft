package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/storepaths"
)

func TestGeneratorProtectedDestination(t *testing.T) {
	seed := []byte("old\n")
	src := filepath.Join(t.TempDir(), "source.md")
	if err := os.WriteFile(src, []byte("# New\n"), 0600); err != nil {
		t.Fatal(err)
	}
	operation := func(path string) error {
		// #nosec G702 -- Re-exec the current Go test binary without a shell; arguments are private fixture paths.
		cmd := exec.Command(os.Args[0], "-test.run=^TestGeneratorProtectedDestinationChild$", "--", src, path)
		b, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, b)
		}
		return nil
	}
	for _, kind := range []string{"direct", "symlink", "hardlink", "disjoint"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "sdlc.db")
			path := target
			if kind == "disjoint" {
				path = filepath.Join(dir, "output.txt")
				target = path
			}
			if err := os.WriteFile(target, seed, 0600); err != nil {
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
			err := operation(path)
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
		if err := os.WriteFile(path, seed, 0600); err != nil {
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
		if err = os.WriteFile(path, seed, 0600); err != nil {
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

func TestGeneratorProtectedDestinationChild(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "--" && len(os.Args) == i+3 {
			flag.CommandLine = flag.NewFlagSet("generator", flag.ExitOnError)
			os.Args = []string{os.Args[0], "-src", os.Args[i+1], "-out", os.Args[i+2]}
			main()
			return
		}
	}
}
