//go:build unix

package enrolltest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollPrivateState(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	err := filepath.WalkDir(cfg.IssuerDirectory, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		i, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if d.IsDir() {
			mode = 0700
		}
		if i.Mode().Perm() != mode || i.Mode()&os.ModeSymlink != 0 {
			t.Fatal("authority permissions are not private")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"witness.json", "continuity.lock"} {
		t.Run(part, func(t *testing.T) {
			path := filepath.Join(cfg.IssuerDirectory, part)
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
			before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			out, diag, err := f.invoke(t)
			if err == nil || len(out) != 0 || !bytes.Contains(diag, []byte(`"error_kind"`)) {
				t.Fatal("unsafe private state accepted")
			}
			if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
				t.Fatal("unsafe state was repaired")
			}
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdhocEnrollPartialAllocationRefuses(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	for _, part := range []string{"empty", "key-only", "witness-only", "lock-only", "locks"} {
		t.Run(part, func(t *testing.T) {
			f := newEnrollmentFixtureExplicit(t, base)
			journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
			if err := journal.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			cfg := enrollmentConfig(t, f.root, f.inputs)
			if err := os.Mkdir(cfg.IssuerDirectory, 0700); err != nil {
				t.Fatal(err)
			}
			name := map[string]string{"key-only": "orphan.key", "witness-only": "witness.json", "lock-only": "continuity.lock", "locks": "continuity.lock"}[part]
			if name != "" {
				if err := os.WriteFile(filepath.Join(cfg.IssuerDirectory, name), []byte("partial"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if part == "locks" {
				if err := os.Link(filepath.Join(cfg.IssuerDirectory, name), filepath.Join(cfg.IssuerDirectory, name+".anchor")); err != nil {
					t.Fatal(err)
				}
			}
			before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			for _, args := range [][]string{nil, {"--rotate"}} {
				out, diag, err := f.invoke(t, args...)
				enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")
				if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
					t.Fatal("existing partial allocation was repaired")
				}
			}
		})
	}
}
func TestAdhocEnrollCorruptJournal(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	for _, raw := range [][]byte{nil, []byte("invalid SQLite")} {
		t.Run(string(raw), func(t *testing.T) {
			f := newB1EnrollmentFixture(t, base)
			path := filepath.Join(f.root, ".weft", "daemon.db")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			before := enrollmentFiles(t, path)
			out, diag, err := f.invoke(t)
			if len(raw) == 0 {
				first := enrollmentResultFromOutput(t, f.root, out, diag, err)
				if first != f.enroll(t) {
					t.Fatal("healed empty journal changed issuer identity")
				}
				return
			}
			if err == nil || len(out) != 0 || !bytes.Contains(diag, []byte(`"adhoc_enrollment_`)) {
				t.Fatal("corrupt journal was accepted or untyped")
			}
			if !reflect.DeepEqual(before, enrollmentFiles(t, path)) {
				t.Fatal("corrupt journal was initialized or replaced")
			}
		})
	}
}

func TestAdhocEnrollRetainedEpochValidation(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	first := f.enroll(t)
	s, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(cfg.IssuerDirectory, first.IssuerEpoch+".key")); err != nil {
		t.Fatal(err)
	}
	// Export can still select its current key; administrative reuse must preserve
	// the ordinary opener's validation of all retained epoch resources.
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reader.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
	closeErr := reader.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("current-key export control: %v %v", err, closeErr)
	}
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	for _, args := range [][]string{nil, {"--rotate"}} {
		out, diag, err := f.invoke(t, args...)
		enrollmentKind(t, out, diag, err, "adhoc_reference_journal_rollback")
		if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
			t.Fatal("missing historical key selected writer or repaired state")
		}
	}
}

func TestAdhocEnrollRedirectedJournal(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "daemon.db")
	if err = enrollmenttest.WriteFixtureFile(target, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(cfg.Path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, cfg.Path); err != nil {
		t.Fatal(err)
	}
	overlap := filepath.Join(f.root, "authority")
	if err = os.Mkdir(overlap, 0700); err != nil {
		t.Fatal(err)
	}
	f.setenv(runtimepath.AuthorityEnv, overlap)
	before := enrollmentFiles(t, outside, cfg.IssuerDirectory, overlap)
	out, diag, err := f.invoke(t)
	enrollmentKind(t, out, diag, err, "adhoc_reference_scope_mismatch")
	if !reflect.DeepEqual(before, enrollmentFiles(t, outside, cfg.IssuerDirectory, overlap)) {
		t.Fatal("redirected journal refusal touched authority or external SQLite state")
	}
}
