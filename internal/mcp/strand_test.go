package mcp

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var strandIDPattern = regexp.MustCompile(`^s-[0-9a-f]{32}$`)

func TestReadOrCreateStrandID_CreatesAndPersists(t *testing.T) {
	root := t.TempDir()

	id, err := ReadOrCreateStrandID(root)
	if err != nil {
		t.Fatalf("ReadOrCreateStrandID: %v", err)
	}
	if !strandIDPattern.MatchString(id) {
		t.Fatalf("strand id %q must match %s", id, strandIDPattern)
	}

	// The id must be persisted under .weft/strand_id.
	path := filepath.Join(root, ".weft", "strand_id")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("strand_id file not written: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != id {
		t.Fatalf("persisted strand id %q != returned %q", got, id)
	}
}

func TestReadOrCreateStrandID_CreatesNoSecondDotfileRoot(t *testing.T) {
	root := t.TempDir()

	if _, err := ReadOrCreateStrandID(root); err != nil {
		t.Fatalf("ReadOrCreateStrandID: %v", err)
	}

	// The helper must not create a second top-level dotfile root beside .weft/.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read project root: %v", err)
	}
	entryNames := make([]string, len(entries))
	for i, entry := range entries {
		entryNames[i] = entry.Name()
	}
	if len(entries) != 1 || entries[0].Name() != ".weft" || !entries[0].IsDir() {
		t.Fatalf("project root entries = %q, want exactly one directory named .weft", entryNames)
	}
}

func TestReadOrCreateStrandID_ReturnsExisting(t *testing.T) {
	root := t.TempDir()

	first, err := ReadOrCreateStrandID(root)
	if err != nil {
		t.Fatalf("first ReadOrCreateStrandID: %v", err)
	}

	second, err := ReadOrCreateStrandID(root)
	if err != nil {
		t.Fatalf("second ReadOrCreateStrandID: %v", err)
	}
	if first != second {
		t.Fatalf("strand id not stable across calls: %q != %q", first, second)
	}
}

func TestReadOrCreateStrandID_SurfacesReadError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "strand_id")
	if err := os.WriteFile(path, []byte("s-existing\n"), 0o000); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	// A non-not-exist read error (permission denied) must be surfaced, not
	// masked by silently overwriting the file.
	if _, err := ReadOrCreateStrandID(root); err == nil {
		t.Fatal("expected a read error to be surfaced, got nil")
	}
}

func TestReadOrCreateStrandID_RegeneratesOnBlankFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// A blank/whitespace-only strand file must not be returned verbatim.
	if err := os.WriteFile(filepath.Join(dir, "strand_id"), []byte("   \n"), 0o644); err != nil {
		t.Fatalf("write blank: %v", err)
	}

	id, err := ReadOrCreateStrandID(root)
	if err != nil {
		t.Fatalf("ReadOrCreateStrandID: %v", err)
	}
	if strings.TrimSpace(id) == "" || !strings.HasPrefix(id, "s-") {
		t.Fatalf("blank strand file must regenerate a valid id, got %q", id)
	}
}
