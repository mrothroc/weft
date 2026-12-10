//go:build unix

package processtest

import (
	"bytes"
	"context"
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
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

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

func enrollmentConfig(t *testing.T, root string) adhoclease.Config {
	t.Helper()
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
	self, e := cliartifact.CLIExecutable()
	if e != nil {
		t.Fatal(e)
	}
	if override := os.Getenv("GO_WEFT_ENROLL_TEST_BINARY"); override != "" {
		self = cliartifact.RequiredCLIOverride(t, override)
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

func TestAdhocEnrollIdempotent(t *testing.T) {
	for _, wal := range []bool{false, true} {
		name := "closed"
		if wal {
			name = "committed_wal_no_writer"
		}
		t.Run(name, func(t *testing.T) {
			f := newEnrollmentFixture(t)
			cfg := f.seed(t)
			mainBefore, e := os.ReadFile(cfg.Path)
			if e != nil {
				t.Fatal(e)
			}
			var expectedEpoch string
			if wal {
				cmd := enrollmentChild(t, "enroll-wal-writer", f.root)
				pipe, e := cmd.StdoutPipe()
				if e != nil {
					t.Fatal(e)
				}
				input, e := cmd.StdinPipe()
				if e != nil {
					t.Fatal(e)
				}
				var diag bytes.Buffer
				cmd.Stderr = &diag
				if e = cmd.Start(); e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { _ = cmd.Process.Kill(); _ = input.Close() })
				var snapshot struct {
					Keys map[string]struct {
						IssuerEpoch string `json:"issuer_epoch"`
					} `json:"keys"`
				}
				if e = json.NewDecoder(pipe).Decode(&snapshot); e != nil {
					t.Fatalf("writer readiness: %v %s", e, diag.String())
				}
				for _, key := range snapshot.Keys {
					expectedEpoch = key.IssuerEpoch
				}
				if expectedEpoch == "" {
					t.Fatal("writer returned no current epoch")
				}
				if e = cmd.Process.Kill(); e != nil {
					t.Fatal(e)
				}
				_ = cmd.Wait()
				_ = input.Close()
				main, e := os.ReadFile(cfg.Path)
				if e != nil || !bytes.Equal(mainBefore, main) {
					t.Fatal("fixture checkpointed main before command")
				}
				if i, e := os.Stat(cfg.Path + "-wal"); e != nil || i.Size() == 0 {
					t.Fatal("fixture has no retained committed WAL")
				}
			}
			before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			first := f.enroll(t)
			after := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			if !reflect.DeepEqual(before[cfg.Path], after[cfg.Path]) {
				t.Fatal("healthy enroll changed main daemon.db bytes or mutation metadata through teardown")
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("healthy enroll changed persistent key/witness/lock state")
			}
			if expectedEpoch != "" && first.IssuerEpoch != expectedEpoch {
				t.Fatal("read-only command missed latest committed WAL epoch")
			}
			second := f.enroll(t)
			if first != second {
				t.Fatal("repeat changed issuer snapshot")
			}
			if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
				t.Fatal("second repeat churned state")
			}
		})
	}
}
