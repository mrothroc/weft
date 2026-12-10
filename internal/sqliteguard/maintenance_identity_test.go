package sqliteguard

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMaintenanceSourcePhysicalIdentity(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.db")
	second := filepath.Join(root, "second.db")
	for _, path := range []string{first, second} {
		if e := os.WriteFile(path, []byte("same bytes"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	one, e := FileIdentity(first)
	if errors.Is(e, ErrSourceIdentityUnsupported) && runtime.GOOS == "windows" {
		t.Skip("native file identity is unsupported")
	}
	if e != nil {
		t.Fatal(e)
	}
	two, e := FileIdentity(second)
	if e != nil {
		t.Fatal(e)
	}
	if one == two {
		t.Fatal("equal content was mistaken for the same physical source")
	}
	alias := filepath.Join(root, "alias.db")
	if e = os.Symlink(first, alias); e != nil {
		t.Fatal(e)
	}
	same, e := FileIdentity(alias)
	if e != nil || same != one {
		t.Fatal("source alias lost physical identity", same, e)
	}
	if e = os.Rename(first, filepath.Join(root, "original.db")); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(first, []byte("same bytes"), 0600); e != nil {
		t.Fatal(e)
	}
	replaced, e := FileIdentity(first)
	if e != nil || replaced == one {
		t.Fatal("source replacement was not detected", replaced, e)
	}
}
