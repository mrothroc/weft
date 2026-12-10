package storepaths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyProjectDBMayExist(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		canonical := filepath.Join(t.TempDir(), ProjectDBFileName)
		if LegacyProjectDBMayExist(canonical) {
			t.Fatal("an absent legacy store should skip inspection")
		}
	})
	t.Run("file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, LegacyProjectDBFileName), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if !LegacyProjectDBMayExist(filepath.Join(dir, ProjectDBFileName)) {
			t.Fatal("a legacy file should trigger inspection")
		}
	})
	t.Run("dangling-symlink", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink("missing-target", filepath.Join(dir, LegacyProjectDBFileName)); err != nil {
			t.Fatal(err)
		}
		if !LegacyProjectDBMayExist(filepath.Join(dir, ProjectDBFileName)) {
			t.Fatal("a dangling legacy symlink should trigger inspection")
		}
	})
	t.Run("non-not-exist-error", func(t *testing.T) {
		loop := filepath.Join(t.TempDir(), "loop")
		if err := os.Symlink("loop", loop); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(loop, LegacyProjectDBFileName)); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected a path error other than os.ErrNotExist, got %v", err)
		}
		if !LegacyProjectDBMayExist(filepath.Join(loop, ProjectDBFileName)) {
			t.Fatal("an indeterminate legacy store path should trigger inspection")
		}
	})
}

func TestForProjectStore_ExplicitDBPath_SiblingsInSameDir(t *testing.T) {
	// An explicit WEFT_DB / --db value points the SDLC/project store at an
	// arbitrary directory (which may be outside the project root). The quest and
	// daemon context stores must resolve as SIBLINGS in that same directory so
	// all three bounded-context DBs live together.
	explicit := "/tmp/custom-location/mystore.db"
	p := ForProjectStore(explicit, "/some/project/root")

	if got, want := p.BaseDir(), "/tmp/custom-location"; got != want {
		t.Fatalf("BaseDir() = %q, want %q", got, want)
	}
	// ProjectDB returns the explicit path verbatim (does not rename to sdlc.db).
	if got, want := p.ProjectDB(), explicit; got != want {
		t.Fatalf("ProjectDB() = %q, want %q", got, want)
	}
	if got, want := p.QuestDB(), "/tmp/custom-location/quest.db"; got != want {
		t.Fatalf("QuestDB() = %q, want %q", got, want)
	}
}

func TestForProjectStore_DefaultProjectRoot_SiblingsUnderWeftDir(t *testing.T) {
	// With no explicit DB path, the base dir is <projectRoot>/.weft and all three
	// context stores resolve there. This is the byte-identical default that must
	// not regress for existing projects.
	root := "/home/dev/proj"
	p := ForProjectStore("", root)

	base := filepath.Join(root, DirName)
	if got := p.BaseDir(); got != base {
		t.Fatalf("BaseDir() = %q, want %q", got, base)
	}
	if got, want := p.ProjectDB(), filepath.Join(base, ProjectDBFileName); got != want {
		t.Fatalf("ProjectDB() = %q, want %q", got, want)
	}
	if got, want := p.QuestDB(), filepath.Join(base, QuestDBFileName); got != want {
		t.Fatalf("QuestDB() = %q, want %q", got, want)
	}
}

func TestForProjectStore_ExplicitDBPathTakesPrecedenceOverProjectRoot(t *testing.T) {
	// When both are set, the explicit DB path wins: the base dir is the explicit
	// file's directory, NOT <projectRoot>/.weft. This mirrors the CLI's dbPath()
	// (WEFT_DB before the default) so quest/daemon land beside the effective DB.
	p := ForProjectStore("/explicit/dir/sdlc.db", "/ignored/root")
	if got, want := p.BaseDir(), "/explicit/dir"; got != want {
		t.Fatalf("BaseDir() = %q, want %q", got, want)
	}
	if got, want := p.QuestDB(), "/explicit/dir/quest.db"; got != want {
		t.Fatalf("QuestDB() = %q, want %q", got, want)
	}
}

func TestForProjectStore_NoContext_ReturnsEmpty(t *testing.T) {
	// With neither an explicit DB path nor a project root, there is no resolvable
	// base and every accessor returns "" so callers can skip registration
	// (matching resolveCoreQuestDBPath's "" contract).
	p := ForProjectStore("", "")
	if got := p.BaseDir(); got != "" {
		t.Fatalf("BaseDir() = %q, want empty", got)
	}
	if got := p.ProjectDB(); got != "" {
		t.Fatalf("ProjectDB() = %q, want empty", got)
	}
	if got := p.QuestDB(); got != "" {
		t.Fatalf("QuestDB() = %q, want empty", got)
	}
}
