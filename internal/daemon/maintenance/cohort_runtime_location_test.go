package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0JournalFollowsEffectiveRuntimeRoot(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	directory, err := hostDirectory()
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(layout.Root, "maintenance")
	// This assertion precedes enrollment: the old implementation and its mutation
	// fail without allowing a misplaced write, even if HOME were inherited.
	if directory != expected {
		t.Fatalf("journal bypasses effective runtime root: got %q, want %q", directory, expected)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := runtimepath.Resolve("", home)
	if err != nil {
		t.Fatal(err)
	}
	homeJournal := filepath.Join(legacy.Root, "maintenance")
	if _, err = os.Stat(homeJournal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("HOME journal already exists: %v", err)
	}
	homeState := filepath.Dir(legacy.Root)
	before, err := os.Stat(homeState)
	if err != nil {
		t.Fatal(err)
	}
	_, finish, err := StartHost(t.Context(), t.TempDir(), "request")
	if err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(expected, "index.json")); err != nil {
		t.Fatal("journal missing from effective runtime", err)
	}
	if _, err = os.Stat(homeJournal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("enrollment touched HOME journal: %v", err)
	}
	after, err := os.Stat(homeState)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("enrollment changed HOME state: %v", err)
	}
}
