package quest

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestQuestDBDestinationOwnKindBeforeOpen(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, "quest.db")
	s, err := NewStore(own)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(own)
	if err != nil {
		t.Fatal("existing native store refused", err)
	}
	_ = s.Close()
	for _, base := range []string{"daemon.db", "sdlc.db", "store-wal", "unknown.sqlite"} {
		t.Run(base, func(t *testing.T) {
			path := filepath.Join(root, base)
			db, e := sql.Open("sqlite", path)
			if e != nil {
				t.Fatal(e)
			}
			_, e = db.Exec(`CREATE TABLE foreign_data(value TEXT);INSERT INTO foreign_data VALUES('retained')`)
			if e != nil {
				t.Fatal(e)
			}
			_ = db.Close()
			original, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			alias := filepath.Join(root, base+"-alias")
			if e = os.Symlink(path, alias); e != nil {
				t.Fatal(e)
			}
			for _, target := range []string{path, alias} {
				opened, e := NewStore(target)
				if opened != nil {
					_ = opened.Close()
				}
				if e == nil {
					t.Fatal("foreign store admitted", target)
				}
				after, e := os.ReadFile(path)
				if e != nil || string(after) != string(original) {
					t.Fatal("refusal changed target", e)
				}
			}
		})
	}
}
func TestQuestDBDestinationBeforeOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "daemon.db")
	s, err := NewStore(path)
	if s != nil {
		_ = s.Close()
	}
	if err == nil {
		t.Fatal("reserved target admitted")
	}
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("refusal created parent", err)
	}
}
