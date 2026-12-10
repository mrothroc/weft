package runtimeregistry

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// newTestRegistry builds a registry rooted at a throwaway temp dir so the
// user's real ~/.weft is never touched.
func newTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "runtime", "workers")
	r, err := NewAt(base)
	if err != nil {
		t.Fatalf("NewAt(%q): %v", base, err)
	}
	return r, base
}

func sampleEntry() Entry {
	return Entry{
		WorkerID:    "worker-a1b2f9",
		PID:         4242,
		StartedAt:   time.Date(2026, 7, 2, 14, 0, 0, 0, time.UTC),
		Exe:         "/usr/local/bin/weft",
		Cwd:         "/Users/dev/repo",
		ProjectRoot: "/Users/dev/repo",
		Mode:        ModeHeadless,
		LogPath:     "/tmp/registry-fixture/worker-a1b2f9.log",
	}
}

func TestWriteCreatesFileWithAllFieldsAndSchemaVersion(t *testing.T) {
	r, base := newTestRegistry(t)
	in := sampleEntry()

	if err := r.Write(in); err != nil {
		t.Fatalf("Write: %v", err)
	}

	path := filepath.Join(base, "worker-a1b2f9.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}

	var got Entry
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal written file: %v", err)
	}
	if got.SchemaVersion != currentSchemaVersion {
		t.Errorf("schema_version = %d, want %d", got.SchemaVersion, currentSchemaVersion)
	}
	if got.WorkerID != in.WorkerID || got.PID != in.PID || got.Exe != in.Exe ||
		got.Cwd != in.Cwd || got.ProjectRoot != in.ProjectRoot ||
		got.Mode != in.Mode || got.LogPath != in.LogPath {
		t.Errorf("round-trip mismatch: got %+v want %+v", got, in)
	}
	if !got.StartedAt.Equal(in.StartedAt) {
		t.Errorf("started_at = %v, want %v", got.StartedAt, in.StartedAt)
	}

	// Every documented field must appear as a JSON key.
	for _, key := range []string{
		"schema_version", "worker_id", "pid", "started_at",
		"exe", "cwd", "project_root", "mode", "log_path",
	} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("written JSON missing key %q; got: %s", key, raw)
		}
	}
}

// AC: grep -riE 'token|secret|credential' on the file returns nothing.
func TestWrittenFileContainsNoCredentialFields(t *testing.T) {
	r, base := newTestRegistry(t)
	if err := r.Write(sampleEntry()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(base, "worker-a1b2f9.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	banned := regexp.MustCompile(`(?i)token|secret|credential|password|apikey|api_key`)
	if loc := banned.FindString(string(raw)); loc != "" {
		t.Fatalf("runtime registry file leaked a credential-shaped token %q in: %s", loc, raw)
	}
}

func TestBaseDirCreatedWith0700(t *testing.T) {
	r, base := newTestRegistry(t)
	if err := r.Write(sampleEntry()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	info, err := os.Stat(base)
	if err != nil {
		t.Fatalf("stat base dir: %v", err)
	}
	if perm := info.Mode().Perm(); perm != fs.FileMode(0o700) {
		t.Errorf("base dir perm = %o, want 0700", perm)
	}
}

func TestEntryFileIs0600(t *testing.T) {
	r, base := newTestRegistry(t)
	if err := r.Write(sampleEntry()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	info, err := os.Stat(filepath.Join(base, "worker-a1b2f9.json"))
	if err != nil {
		t.Fatalf("stat entry file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != fs.FileMode(0o600) {
		t.Errorf("entry file perm = %o, want 0600", perm)
	}
}

// AC: the path differs from ~/.weft/workers/ (the credential dir).
func TestRuntimePathDistinctFromCredentialDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", "")
	// The default base dir must be ~/.weft/runtime/workers, NOT ~/.weft/workers.
	def, err := DefaultBaseDir()
	if err != nil {
		t.Fatalf("DefaultBaseDir: %v", err)
	}
	layout, resolveErr := runtimepath.Current()
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if def != layout.Workers() {
		t.Errorf("default base dir = %q, want suffix .weft/runtime/workers", def)
	}
	if strings.HasSuffix(filepath.ToSlash(def), ".weft/workers") {
		t.Fatalf("default base dir collides with the credential dir: %q", def)
	}
	// The runtime segment is what keeps it off the credential/pin path.
	if !strings.Contains(filepath.ToSlash(def), "/runtime/") {
		t.Errorf("default base dir %q missing the runtime segment", def)
	}
}

func TestAtomicWriteLeavesNoTempResidue(t *testing.T) {
	r, base := newTestRegistry(t)
	if err := r.Write(sampleEntry()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp residue left behind: %s", e.Name())
		}
	}
}

func TestReadRoundTrip(t *testing.T) {
	r, _ := newTestRegistry(t)
	in := sampleEntry()
	if err := r.Write(in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := r.Read(in.WorkerID)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.WorkerID != in.WorkerID || got.PID != in.PID || !got.StartedAt.Equal(in.StartedAt) {
		t.Errorf("Read mismatch: got %+v want %+v", got, in)
	}
}

func TestReadMissingReturnsNotExist(t *testing.T) {
	r, _ := newTestRegistry(t)
	_, err := r.Read("nope")
	if !os.IsNotExist(err) {
		t.Errorf("Read missing = %v, want os.IsNotExist", err)
	}
}

func TestListReturnsAllValidSkipsMalformedAndLock(t *testing.T) {
	r, base := newTestRegistry(t)
	a := sampleEntry()
	a.WorkerID = "worker-aaa"
	b := sampleEntry()
	b.WorkerID = "worker-bbb"
	if err := r.Write(a); err != nil {
		t.Fatalf("Write a: %v", err)
	}
	if err := r.Write(b); err != nil {
		t.Fatalf("Write b: %v", err)
	}
	// A malformed *.json entry must be skipped, not fatal.
	if err := os.WriteFile(filepath.Join(base, "worker-broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write malformed: %v", err)
	}
	// The lock file (and any temp) must never surface in List.
	if err := os.WriteFile(filepath.Join(base, lockFileName), nil, 0o600); err != nil {
		t.Fatalf("write lock file: %v", err)
	}

	got, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	ids := map[string]bool{}
	for _, e := range got {
		ids[e.WorkerID] = true
	}
	if len(got) != 2 || !ids["worker-aaa"] || !ids["worker-bbb"] {
		t.Errorf("List = %+v, want exactly worker-aaa and worker-bbb", got)
	}
}

func TestListOwnsWorkerEntryNamespace(t *testing.T) {
	for _, kind := range []string{"log_sidecars", "mismatched_identity", "invalid_filename_identity"} {
		t.Run(kind, func(t *testing.T) {
			r, base := newTestRegistry(t)
			real := sampleEntry()
			if err := r.Write(real); err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{}
			if kind == "log_sidecars" {
				log := real.WorkerID + ".log"
				files[log+logsink.CaptureReceiptSuffix] = []byte(`{"format":2,"crash":"lost","reason":"no_complete_crash_receipt"}`)
				const ordinary = `{"evidence_schema":1,"format":2,"generation":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","role":"ordinary","identity":{"Device":"16777234","Inode":123456,"BirthSeconds":1783000800,"BirthNanos":1},"digest":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
				files[log+logsink.GenerationSuffix] = []byte(ordinary)
				files[log+".1"+logsink.GenerationSuffix] = []byte(ordinary)
				files[logsink.CrashPath(log)+logsink.GenerationSuffix] = []byte(strings.Replace(ordinary, `"ordinary"`, `"crash"`, 1))
			} else {
				other := sampleEntry()
				stem := "worker-filename"
				other.WorkerID = "worker-decoded"
				if kind == "invalid_filename_identity" {
					stem = ".hidden-worker"
					other.WorkerID = stem
				}
				raw, err := json.Marshal(other)
				if err != nil {
					t.Fatal(err)
				}
				files[stem+".json"] = raw
			}
			for name, raw := range files {
				if err := os.WriteFile(filepath.Join(base, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].WorkerID != real.WorkerID {
				t.Fatalf("registry namespace admitted non-entry files: got %+v; want only %q", got, real.WorkerID)
			}
		})
	}
}

// Regression: List must not treat the base dir as a glob pattern. A base dir
// (or home dir) containing filepath metacharacters like '[' would make
// filepath.Glob mis-parse and silently return no entries.
func TestListWorksWithGlobMetacharsInBaseDir(t *testing.T) {
	base := filepath.Join(t.TempDir(), "home[1]", "runtime", "workers")
	r, err := NewAt(base)
	if err != nil {
		t.Fatalf("NewAt: %v", err)
	}
	e := sampleEntry()
	e.WorkerID = "worker-meta"
	if err := r.Write(e); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].WorkerID != "worker-meta" {
		t.Errorf("List over base dir with glob metachars = %+v, want single worker-meta", got)
	}
}

func TestListMissingBaseDirIsEmpty(t *testing.T) {
	parent := t.TempDir()
	r, err := NewAt(filepath.Join(parent, "never", "created"))
	if err != nil {
		t.Fatalf("NewAt: %v", err)
	}
	got, err := r.List()
	if err != nil {
		t.Fatalf("List on missing dir: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("List on missing dir = %+v, want empty", got)
	}
	// A read must not create anything: e2e and isolated runs point HOME at a
	// project checkout, where a created dir or lock file dirties the tree.
	if _, err := os.Stat(filepath.Join(parent, "never")); !os.IsNotExist(err) {
		t.Errorf("List created the base dir (stat err = %v); a read must not write", err)
	}
}

// TestListDoesNotCreateLockFile pins that a read of an existing registry that has
// never been written (no lock file yet) neither creates the lock file nor misses
// entries.
func TestListDoesNotCreateLockFile(t *testing.T) {
	base := filepath.Join(t.TempDir(), "workers")
	if err := os.MkdirAll(base, baseDirPerm); err != nil {
		t.Fatal(err)
	}
	r, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.List(); err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, lockFileName)); !os.IsNotExist(err) {
		t.Fatalf("List created %s (stat err = %v); a read must not write", lockFileName, err)
	}
	// Once a writer has run, List still sees its entry (and still writes nothing).
	if err := r.Write(sampleEntry()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	before, _ := os.ReadDir(base)
	got, err := r.List()
	if err != nil || len(got) != 1 {
		t.Fatalf("List after write = %+v, %v; want one entry", got, err)
	}
	after, _ := os.ReadDir(base)
	if len(after) != len(before) {
		t.Fatalf("List changed the registry dir: %d entries before, %d after", len(before), len(after))
	}
}

func TestRemoveDeletesEntry(t *testing.T) {
	r, base := newTestRegistry(t)
	in := sampleEntry()
	if err := r.Write(in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := r.Remove(in.WorkerID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, in.WorkerID+".json")); !os.IsNotExist(err) {
		t.Errorf("entry file still present after Remove: %v", err)
	}
}

func TestRemoveMissingIsNoError(t *testing.T) {
	r, _ := newTestRegistry(t)
	if err := r.Remove("ghost"); err != nil {
		t.Errorf("Remove missing = %v, want nil", err)
	}
}

func TestWriteRejectsInvalidWorkerID(t *testing.T) {
	r, _ := newTestRegistry(t)
	for _, id := range []string{"", "a/b", `a\b`, "../escape", "."} {
		e := sampleEntry()
		e.WorkerID = id
		if err := r.Write(e); err == nil {
			t.Errorf("Write with worker_id %q: expected error, got nil", id)
		}
	}
}

func TestWriteRejectsUnknownMode(t *testing.T) {
	r, _ := newTestRegistry(t)
	e := sampleEntry()
	e.Mode = "wat"
	if err := r.Write(e); err == nil {
		t.Errorf("Write with unknown mode: expected error, got nil")
	}
}

func TestWriteAcceptsBothValidModes(t *testing.T) {
	r, _ := newTestRegistry(t)
	for _, m := range []Mode{ModeForeground, ModeHeadless} {
		e := sampleEntry()
		e.WorkerID = "worker-" + string(m)
		e.Mode = m
		if err := r.Write(e); err != nil {
			t.Errorf("Write mode %q: %v", m, err)
		}
	}
}

func TestReadRejectsNewerSchemaVersion(t *testing.T) {
	r, base := newTestRegistry(t)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatalf("mkdir base: %v", err)
	}
	future := sampleEntry()
	future.SchemaVersion = currentSchemaVersion + 1
	raw, _ := json.Marshal(future)
	if err := os.WriteFile(filepath.Join(base, future.WorkerID+".json"), raw, 0o600); err != nil {
		t.Fatalf("seed future entry: %v", err)
	}
	if _, err := r.Read(future.WorkerID); err == nil {
		t.Errorf("Read newer schema_version: expected error, got nil")
	}
}

func TestConcurrentWritesAreSerialized(t *testing.T) {
	r, base := newTestRegistry(t)
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := sampleEntry()
			e.WorkerID = "worker-concurrent"
			e.PID = 1000 + i
			if err := r.Write(e); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Write error: %v", err)
	}
	// The surviving file must be well-formed (no torn write).
	raw, err := os.ReadFile(filepath.Join(base, "worker-concurrent.json"))
	if err != nil {
		t.Fatalf("read after concurrent writes: %v", err)
	}
	var got Entry
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("torn write - file not valid JSON: %v (%s)", err, raw)
	}
}
