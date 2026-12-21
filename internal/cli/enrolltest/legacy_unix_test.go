//go:build unix

package enrolltest

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type enrollmentFixture struct{ root string }

func newEnrollmentFixture(t *testing.T) enrollmentFixture {
	t.Helper()
	return enrollmentFixture{enrollmenttest.LegacyRoot(t)}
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
	return enrollmenttest.Child(t, captureFixtureInputs(), marker, args...)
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

type enrollmentFile = enrollmenttest.File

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
		e := enrollmenttest.WalkFiles(root, parent, path, out)
		if e = errors.Join(e, root.Close()); e != nil {
			t.Fatal(e)
		}
	}
	return out
}
