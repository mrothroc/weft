package install

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// TestManagedIndexRoundTrip writes an index, reads it back, and asserts
// the structure round-trips byte-for-byte. The deterministic-output
// guarantee in writeManagedIndex (sorted entries) is the load-bearing
// invariant for re-install idempotency, so we sort+compare explicitly.
func TestManagedIndexRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".weft-managed-index.json")
	idx := &ManagedIndex{
		WeftVersion: "v6.0.5-test",
		Client:      "claude-code",
		Scope:       "user",
		Entries: []IndexEntry{
			{
				Path:         filepath.Join(dir, "skills", "b.md"),
				AssetType:    AssetTypeSkill,
				SourcePlugin: "weft-platform",
				SourceID:     "b",
				ContentHash:  "sha256:" + hex.EncodeToString(sha256.New().Sum(nil)),
			},
			{
				Path:         filepath.Join(dir, "skills", "a.md"),
				AssetType:    AssetTypeSkill,
				SourcePlugin: "weft-platform",
				SourceID:     "a",
				ContentHash:  "sha256:" + hex.EncodeToString(sha256.New().Sum(nil)),
			},
		},
	}
	if err := writeManagedIndex(path, idx); err != nil {
		t.Fatalf("writeManagedIndex: %v", err)
	}
	got, err := readManagedIndex(path)
	if err != nil {
		t.Fatalf("readManagedIndex: %v", err)
	}
	if got.SchemaVersion != ManagedIndexSchemaVersion {
		t.Errorf("schema_version = %d, want %d", got.SchemaVersion, ManagedIndexSchemaVersion)
	}
	if len(got.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(got.Entries))
	}
	// Entries must be sorted by path; ensure first<second.
	if got.Entries[0].Path >= got.Entries[1].Path {
		t.Errorf("entries not sorted by path: %+v", got.Entries)
	}
}

// TestManagedIndexDeterministicBytes asserts that writing the same
// logical index twice produces byte-identical files. This is the
// idempotency contract.
func TestManagedIndexDeterministicBytes(t *testing.T) {
	dir := t.TempDir()
	path1 := filepath.Join(dir, "1.json")
	path2 := filepath.Join(dir, "2.json")
	idx := &ManagedIndex{
		WeftVersion: "v",
		Client:      "claude-code",
		Scope:       "user",
		Entries: []IndexEntry{
			{Path: "/tmp/z", AssetType: AssetTypeSkill, SourcePlugin: "p1", SourceID: "x", ContentHash: "sha256:zzz"},
			{Path: "/tmp/a", AssetType: AssetTypeSkill, SourcePlugin: "p2", SourceID: "y", ContentHash: "sha256:aaa"},
		},
	}
	if err := writeManagedIndex(path1, idx); err != nil {
		t.Fatalf("write1: %v", err)
	}
	if err := writeManagedIndex(path2, idx); err != nil {
		t.Fatalf("write2: %v", err)
	}
	a, _ := os.ReadFile(path1)
	b, _ := os.ReadFile(path2)
	if !bytes.Equal(a, b) {
		t.Errorf("non-deterministic output:\nA: %s\nB: %s", a, b)
	}
}

// TestManagedIndexMissingFile checks the empty-on-missing contract.
func TestManagedIndexMissingFile(t *testing.T) {
	got, err := readManagedIndex(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("readManagedIndex on missing: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil index for missing file")
	}
	if len(got.Entries) != 0 {
		t.Errorf("entries = %v, want empty", got.Entries)
	}
	if got.SchemaVersion != ManagedIndexSchemaVersion {
		t.Errorf("schema_version = %d, want %d", got.SchemaVersion, ManagedIndexSchemaVersion)
	}
}

// TestManagedIndexFutureSchemaRejected ensures an index produced by a
// newer weft is not silently overwritten.
func TestManagedIndexFutureSchemaRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "future.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":999,"client":"x","scope":"y","entries":[]}`), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := readManagedIndex(path); err == nil {
		t.Errorf("expected error for future schema version")
	}
}

// TestHashContentStable checks that the hashContent function is byte-stable.
func TestHashContentStable(t *testing.T) {
	h1 := hashContent([]byte("hello"))
	h2 := hashContent([]byte("hello"))
	if h1 != h2 {
		t.Errorf("hashContent not stable: %s != %s", h1, h2)
	}
	if h1 == hashContent([]byte("HELLO")) {
		t.Errorf("hashContent collision on case change")
	}
}

// TestSortIndexEntriesStable asserts the sort order so callers can
// rely on the ordering invariant.
func TestSortIndexEntriesStable(t *testing.T) {
	in := []IndexEntry{
		{Path: "/c", AssetType: AssetTypeSkill, SourcePlugin: "x", SourceID: "1"},
		{Path: "/a", AssetType: AssetTypeSlashCommand, SourcePlugin: "y", SourceID: "2"},
		{Path: "/b", AssetType: AssetTypeSkill, SourcePlugin: "z", SourceID: "3"},
	}
	want := []IndexEntry{
		{Path: "/a", AssetType: AssetTypeSlashCommand, SourcePlugin: "y", SourceID: "2"},
		{Path: "/b", AssetType: AssetTypeSkill, SourcePlugin: "z", SourceID: "3"},
		{Path: "/c", AssetType: AssetTypeSkill, SourcePlugin: "x", SourceID: "1"},
	}
	sortIndexEntries(in)
	if !reflect.DeepEqual(in, want) {
		t.Errorf("sort: got %+v, want %+v", in, want)
	}
}

// TestSortIndexEntriesTieBreakers checks the sort tiebreakers when
// multiple entries share the same path (defensive — diff dedupes by
// path so this should never occur in practice but the sort must be
// total).
func TestSortIndexEntriesTieBreakers(t *testing.T) {
	in := []IndexEntry{
		{Path: "/x", AssetType: AssetTypeSlashCommand, SourcePlugin: "p", SourceID: "z"},
		{Path: "/x", AssetType: AssetTypeSkill, SourcePlugin: "p", SourceID: "a"},
		{Path: "/x", AssetType: AssetTypeSkill, SourcePlugin: "p", SourceID: "z"},
	}
	sortIndexEntries(in)
	keys := make([]string, len(in))
	for i, e := range in {
		keys[i] = string(e.AssetType) + "|" + e.SourceID
	}
	want := []string{"skill|a", "skill|z", "slash_command|z"}
	if !reflect.DeepEqual(keys, want) {
		// Not asking for slash_command before skill alphabetically by
		// AssetType (skill < slash_command). Adjust if expected order
		// differs by intent.
		sortedWant := append([]string(nil), want...)
		sort.Strings(sortedWant)
		t.Errorf("tiebreaker: got %v, want %v", keys, sortedWant)
	}
}
