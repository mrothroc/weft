//go:build unix

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// This helper runs only the test-built executable, under runtimeenv's TestMain.
func TestAdhocEnrollProcess(t *testing.T) {
	args := os.Args
	for i, arg := range args {
		if arg != "enroll-cli" && arg != "enroll-wal-writer" && arg != "enroll-owner" {
			continue
		}
		if arg == "enroll-wal-writer" || arg == "enroll-owner" {
			cfg := enrollmentConfig(t, args[i+1])
			s, err := adhoclease.Open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := func() error {
				if arg == "enroll-owner" {
					return nil
				}
				return s.RotateReferenceIssuer(t.Context())
			}(); err != nil {
				t.Fatal(err)
			}
			snapshot, err := s.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(os.Stdout).Encode(snapshot); err != nil {
				t.Fatal(err)
			}
			if arg == "enroll-owner" {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				os.Exit(0)
			}
			_, _ = io.Copy(io.Discard, os.Stdin)
			_ = s.Close()
			os.Exit(0)
		}
		os.Args = append([]string{args[0]}, args[i+1:]...)
		if os.Getenv("GO_WEFT_ENROLL_BROKEN_OUTPUT") == "1" {
			_ = os.Stdout.Close()
		}
		if os.Getenv("GO_WEFT_ISSUER_BROKEN_OUTPUT") == "1" {
			issuerContextCmd.SetOut(&adhocIssuerFailingWriter{reached: os.Getenv("GO_WEFT_ISSUER_OUTPUT_REACHED")})
		}
		Execute()
		os.Exit(0)
	}
}

type enrollmentFixture struct{ root string }

func newEnrollmentFixture(t *testing.T) enrollmentFixture {
	t.Helper()
	physical := func(path string) string {
		if e := os.Chmod(path, 0700); e != nil {
			t.Fatal(e)
		}
		p, e := filepath.EvalSymlinks(path)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	home := physical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_DB", "")
	for _, name := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_AUTH_TOKEN_PATH", "WEFT_TENANT_ID", "WEFT_WORKER_CREDENTIAL"} {
		t.Setenv(name, "")
	}
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cold-cache"))
	t.Setenv(runtimepath.AuthorityEnv, physical(t.TempDir()))
	t.Setenv(runtimepath.Env, physical(t.TempDir()))
	return enrollmentFixture{physical(t.TempDir())}
}

func enrollmentConfig(t *testing.T, root string, supplied ...fixtureInputs) adhoclease.Config {
	t.Helper()
	if len(supplied) > 0 {
		return enrollmenttest.Config(t, enrollmenttest.Inputs{Inputs: supplied[0].Inputs}, root, admissionstore.New)
	}
	layout, e := runtimepath.Current()
	if e != nil {
		t.Fatal(e)
	}
	cfg, e := admissionstore.New(filepath.Join(root, ".weft", "daemon.db")).AdhocConfig(t.Context(), layout, runtimepath.Capture())
	if e != nil {
		t.Fatal(e)
	}
	return cfg
}

func (f enrollmentFixture) seed(t *testing.T) adhoclease.Config {
	t.Helper()
	if e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).Initialize(t.Context()); e != nil {
		t.Fatal(e)
	}
	cfg := enrollmentConfig(t, f.root)
	s, e := adhoclease.Open(t.Context(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	return cfg
}

func enrollmentChild(t *testing.T, marker string, args ...string) *exec.Cmd {
	t.Helper()
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	if override := os.Getenv("GO_WEFT_ENROLL_TEST_BINARY"); override != "" {
		self = override
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	// #nosec G702 -- Re-exec the current Go test binary or its private overlay build, without a shell.
	cmd := exec.CommandContext(ctx, self, append([]string{"-test.run=^TestAdhocEnrollProcess$", "--", marker}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = os.Environ()
	return cmd
}

func (f enrollmentFixture) invoke(t *testing.T, args ...string) ([]byte, []byte, error) {
	t.Helper()
	cmd := enrollmentChild(t, "enroll-cli", append([]string{"adhoc", "enroll", "--root", f.root, "--json"}, args...)...)
	var out, diagnostic bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &diagnostic
	err := cmd.Run()
	return out.Bytes(), diagnostic.Bytes(), err
}

func (f enrollmentFixture) enroll(t *testing.T, args ...string) enrollmentResult {
	t.Helper()
	out, diag, e := f.invoke(t, args...)
	return enrollmentResultFromOutput(t, f.root, out, diag, e)
}

func TestAdhocEnrollFresh(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	got := f.enroll(t)
	cfg := enrollmentConfig(t, f.root, f.inputs)
	reader, e := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	b, e := reader.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
	closeErr := reader.Close()
	if e != nil || closeErr != nil {
		t.Fatalf("unpublished issuer: %v %v", e, closeErr)
	}
	for _, key := range b.Keys {
		if key.IssuerID != got.IssuerID || key.IssuerEpoch != got.IssuerEpoch || key.HistoryOnly {
			t.Fatal("command disagrees with export owner")
		}
	}
	db, e := sql.Open("sqlite", "file:"+cfg.Path+"?mode=ro&_pragma=query_only(1)")
	if e != nil {
		t.Fatal(e)
	}
	var runs int
	e = db.QueryRow(`SELECT (SELECT count(*) FROM dispatch_admissions)+(SELECT count(*) FROM adhoc_grants)+(SELECT count(*) FROM adhoc_operations)+(SELECT count(*) FROM adhoc_task_bindings)+(SELECT count(*) FROM adhoc_issued_references)+(SELECT count(*) FROM adhoc_execution_drains)`).Scan(&runs)
	ce := db.Close()
	if e != nil || ce != nil || runs != 0 {
		t.Fatalf("fresh enrollment created execution state: count=%d read=%v close=%v", runs, e, ce)
	}
	for _, path := range []string{filepath.Join(f.root, ".weft", "quest.db"), filepath.Join(f.root, ".weft", "sdlc.db"), f.inputs.Getenv("WEFT_BUNDLED_PLUGIN_CACHE")} {
		// #nosec G703 -- Read-only absence check under this fixture's source or isolated cache.
		if _, e := os.Stat(path); !os.IsNotExist(e) {
			t.Fatalf("unexpected app artifact: %s", path)
		}
	}
}

type enrollmentFile struct {
	Bytes []byte
	Mode  os.FileMode
	Size  int64
	Mod   time.Time
	Stat  map[string]any
}

func enrollmentFiles(t *testing.T, paths ...string) map[string]enrollmentFile {
	t.Helper()
	out := map[string]enrollmentFile{}
	for _, path := range paths {
		path = filepath.Clean(path)
		parent := filepath.Dir(path)
		root, err := os.OpenRoot(parent)
		if err != nil {
			t.Fatal(err)
		}
		// #nosec G703 -- Paths belong to isolated test fixtures; os.Root anchors content reads during traversal.
		e := filepath.WalkDir(path, func(p string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if strings.HasSuffix(p, "daemon.db-wal") || strings.HasSuffix(p, "daemon.db-shm") {
				return nil
			}
			i, e := os.Lstat(p)
			if e != nil {
				return e
			}
			var b []byte
			if !d.IsDir() {
				relative, e := filepath.Rel(parent, p)
				if e != nil {
					return e
				}
				file, e := root.Open(relative)
				if e != nil {
					return e
				}
				b, e = io.ReadAll(file)
				if e = errors.Join(e, file.Close()); e != nil {
					return e
				}
			}
			stat := map[string]any{}
			v := reflect.ValueOf(i.Sys()).Elem()
			typ := v.Type()
			for j := 0; j < v.NumField(); j++ {
				name := typ.Field(j).Name
				if strings.HasPrefix(name, "Atim") {
					continue
				}
				stat[name] = v.Field(j).Interface()
			}
			out[p] = enrollmentFile{b, i.Mode(), i.Size(), i.ModTime(), stat}
			return nil
		})
		if e = errors.Join(e, root.Close()); e != nil {
			t.Fatal(e)
		}
	}
	return out
}

func TestAdhocEnrollHealthyFilesystemInert(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	layout, e := f.inputs.Layout()
	if e != nil {
		t.Fatal(e)
	}
	if e = os.RemoveAll(layout.Root); e != nil {
		t.Fatal(e)
	}
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	f.enroll(t)
	// docs/architecture/adhoc-issuer-context.md:45; operator ruling KB bbb19bd3 allows only runtime maintenance bookkeeping.
	if e = checkInspectionRuntime(layout.Root); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
		t.Fatal("healthy inspection mutated authority")
	}
}

func TestAdhocEnrollExistingReaderControl(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	if err := journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := journal.AdhocConfig(t.Context(), layout, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	authority, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	want, readErr := authority.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
	closeErr := authority.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("production enrollment control failed: read=%v close=%v", readErr, closeErr)
	}
	before, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	witnessPath := filepath.Join(cfg.IssuerDirectory, "witness.json")
	witness, err := os.ReadFile(witnessPath)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := reader.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
	closeErr = reader.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read-only control failed: read=%v close=%v", readErr, closeErr)
	}
	after, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	afterWitness, err := os.ReadFile(witnessPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !bytes.Equal(witness, afterWitness) {
		t.Fatal("existing-reader control changed the main journal or witness")
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Fatal("existing-reader control disagrees with the production issuer")
	}
}
