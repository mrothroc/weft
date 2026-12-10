package storepaths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProtectedDestinationIdentityAndNoCreate(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"daemon.db", "sdlc.db", "quest.db", "DAEMON.DB", "SOURCE.DB-WAL", "source.db-wal", "witness.json", "maintenance/index.json", ".weft/custom.db"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, name)
			checked, err := RefuseProtectedDestination(path, nil, nil)
			if checked != nil {
				_ = checked.Close()
			}
			if !errors.Is(err, ErrProtectedDestination) {
				t.Fatal("protected target accepted", err)
			}
			if _, err = os.Stat(filepath.Dir(path)); filepath.Dir(path) != root && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusal created parent", err)
			}
		})
	}
}
func TestProtectedDestinationAliasesAndOpenRace(t *testing.T) {
	root := t.TempDir()
	protected := filepath.Join(root, "daemon.db")
	if err := os.WriteFile(protected, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			alias := filepath.Join(root, kind)
			var err error
			if kind == "symlink" {
				err = os.Symlink(protected, alias)
			} else {
				err = os.Link(protected, alias)
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := RefuseProtectedDestination(alias, []string{protected}, nil)
			if c != nil {
				_ = c.Close()
			}
			if !errors.Is(err, ErrProtectedDestination) {
				t.Fatal("protected alias accepted", err)
			}
		})
	}
	target := filepath.Join(root, "output.txt")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := RefuseProtectedDestination(target, []string{protected}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err = os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(protected, target); err != nil {
		t.Fatal(err)
	}
	f, err := c.Root.OpenFile(c.Name, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err = c.VerifyFile(f); !errors.Is(err, ErrProtectedDestination) {
		t.Fatal("substituted descriptor accepted", err)
	}
	data, err := os.ReadFile(protected)
	if err != nil || string(data) != "retained" {
		t.Fatal("protected bytes changed", err)
	}
}
