package storepaths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProtectedDestinationRevalidatesOpenedKind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(path, []byte("ordinary"), 0600); err != nil {
		t.Fatal(err)
	}
	checked, err := RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = checked.Close() }()
	// Reuse the inode: identity alone cannot certify its current store kind.
	before := []byte("SQLite format 3\x00retained")
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := checked.Root.OpenFile(checked.Name, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err = checked.VerifyFile(file); !errors.Is(err, ErrProtectedDestination) {
		t.Fatal("changed kind admitted", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("kind refusal modified data", err)
	}
}
func TestProtectedDestinationOrdinaryOutputControl(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.txt")
	for range 2 {
		checked, err := RefuseProtectedDestination(path, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		flags := os.O_RDWR
		if checked.Fresh() {
			flags |= os.O_CREATE | os.O_EXCL
		}
		file, err := checked.Root.OpenFile(checked.Name, flags, 0600)
		if err != nil {
			t.Fatal(err)
		}
		err = checked.VerifyFile(file)
		if err == nil {
			err = file.Truncate(0)
		}
		if err == nil {
			_, err = file.WriteString("ordinary")
		}
		if e := errors.Join(err, file.Close(), checked.Close()); e != nil {
			t.Fatal(e)
		}
	}
}
