package executor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
)

// worktreeRecordVariant provisions a managed worktree and rewrites its record
// so the version key is spelled exactly as key. It returns the isolated record
// path and a cleanup that removes the provisioned worktree.
func worktreeRecordVariant(t *testing.T, key string) (string, func()) {
	t.Helper()
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "strict-record", RepoURL: repo, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	version, ok := fields["version"]
	if !ok {
		t.Fatal("fixture record has no version key")
	}
	delete(fields, "version")
	if key != "" {
		fields[key] = version
	}
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), worktreeRecordFileName)
	if err := os.WriteFile(path, changed, 0600); err != nil { // #nosec G703 -- fixed record filename below this test's own t.TempDir.
		t.Fatal(err)
	}
	return path, func() {
		if err := p.Cleanup(t.Context(), ws); err != nil {
			t.Error(err)
		}
	}
}

// A case-variant version key is one valid JSON object, so it reaches the
// field_case rule rather than a trailing-value or missing-version refusal.
func TestWorktreeRecordCaseVariantVersionKey(t *testing.T) {
	path, cleanup := worktreeRecordVariant(t, "VERSION")
	defer cleanup()
	_, err := readWorktreeRecord(path)
	var strict *jsonstrict.Error
	if !errors.As(err, &strict) || strict.Rule != "field_case" || strict.Path != "$.VERSION" {
		t.Fatalf("readWorktreeRecord = %v, want field_case refusal at $.VERSION", err)
	}
}

func TestWorktreeRecordMissingVersionKey(t *testing.T) {
	path, cleanup := worktreeRecordVariant(t, "")
	defer cleanup()
	_, err := readWorktreeRecord(path)
	if !errors.Is(err, errWorktreeRecordVersion) || !strings.Contains(err.Error(), "missing workspace record version") {
		t.Fatalf("readWorktreeRecord = %v, want explicit missing-version refusal", err)
	}
}

func TestWorktreeRecordPrivateStoreSchema(t *testing.T) {
	path, cleanup := worktreeRecordVariant(t, "version")
	defer cleanup()
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	record.Version = 8
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	previous, err := readWorktreeRecord(path)
	if err != nil || !record.Equal(previous) {
		t.Fatalf("v8 changed: %v", err)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	raw, err := root.ReadFile(worktreeRecordFileName)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"store_id", "execution_id", "private_store"} {
		changed := strings.Replace(string(raw), "{", "{"+strconv.Quote(field)+":null,", 1)
		if err := root.WriteFile(worktreeRecordFileName, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readWorktreeRecord(path); err == nil {
			t.Errorf("v8 accepted %s", field)
		}
	}
	record.PrivateStore = true
	if err := writeWorktreeRecord(path, *record); err == nil {
		t.Fatal("v8 emitted private fields")
	}
	record.Version = WorktreeRecordVersion
	if err := writeWorktreeRecord(path, *record); err == nil {
		t.Fatal("ready layout accepted missing directory identity")
	}
}
