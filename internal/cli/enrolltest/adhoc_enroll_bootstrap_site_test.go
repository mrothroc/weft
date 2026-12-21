//go:build unix

package enrolltest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// enrollmentBootstrapSiteOverlay is a test-build-only source overlay. The
// ordinary enrollment build has no private SQLite module, so the WAL builds'
// SQLiteTraceOverlay cannot stamp its errors with a construction site. This
// overlay wraps the read-only return sites of the administrative enrollment
// bootstrap with a fixed label carried on the returned error, so a SQLITE_BUSY
// leaf names the code that returned it. It changes no production source and is
// compiled only into the generated test binary.
//
// The labels mirror the three bootstrap paths:
//
//	P1 readAuthority busy after a probe whose schema read succeeded
//	P2 EnrollmentEligible busy after a non-qualifying probe error
//	P3 WithEnrollmentReader busy after a successful probe
//
// and their counterparts in bootstrapAdhocAuthorityHeld (H1/H2/H3), which is
// where the administrative first-use path re-probes.
func enrollmentBootstrapSiteOverlay(t *testing.T, changes map[string][]byte) {
	t.Helper()
	replace := func(path, anchor, replacement string) {
		t.Helper()
		raw := changes[path]
		if raw == nil {
			var err error
			raw, err = os.ReadFile(cliartifact.RepositoryPath(path))
			if err != nil {
				t.Fatal(err)
			}
		}
		if count := bytes.Count(raw, []byte(anchor)); count != 1 {
			t.Fatalf("enrollment bootstrap site overlay: anchor %q matches %d times in %s, want 1", anchor, count, path)
		}
		changes[path] = bytes.Replace(raw, []byte(anchor), []byte(replacement), 1)
	}
	const ownerPath = "internal/daemon/dispatch/admissionstore/adhoc_owner.go"
	const heldPath = "internal/daemon/dispatch/admissionstore/adhoc_enroll.go"

	replace(ownerPath, `if !qualified {
				if _, e := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); e != nil {
					return nil, out, e
				}
				return nil, out, probeErr
			}`, `if !qualified {
				if _, e := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); e != nil {
					return nil, out, enrollmentBootstrapSite("P2", e)
				}
				return nil, out, enrollmentBootstrapSite("P1", probeErr)
			}`)
	replace(ownerPath, `if err != nil || !provision {
				return store, out, err
			}`, `if err != nil || !provision {
				return store, out, enrollmentBootstrapSite("P3", err)
			}`)

	replace(heldPath, `if _, classificationErr := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); classificationErr != nil {
			return nil, out, classificationErr
		}
		return nil, out, err`, `if _, classificationErr := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); classificationErr != nil {
			return nil, out, enrollmentBootstrapSite("H2", classificationErr)
		}
		return nil, out, enrollmentBootstrapSite("H1", err)`)
	replace(heldPath, "\treturn nil, out, err\n}\n\nfunc (s *Store) validateAdhocJournal() error {", "\treturn nil, out, enrollmentBootstrapSite(\"H3\", err)\n}\n\nfunc (s *Store) validateAdhocJournal() error {")

	raw := changes[ownerPath]
	if bytes.Contains(raw, []byte("type enrollmentBootstrapSiteError struct")) {
		t.Fatal("enrollment bootstrap site overlay: wrapper already present")
	}
	changes[ownerPath] = append(raw, []byte(`
type enrollmentBootstrapSiteError struct {
	site  string
	cause error
}

func (e *enrollmentBootstrapSiteError) Error() string {
	return "enrollment bootstrap site " + e.site + ": " + e.cause.Error()
}
func (e *enrollmentBootstrapSiteError) Unwrap() error          { return e.cause }
func (e *enrollmentBootstrapSiteError) EnrollmentSite() string { return e.site }

func enrollmentBootstrapSite(site string, cause error) error {
	if cause == nil {
		return nil
	}
	return &enrollmentBootstrapSiteError{site: site, cause: cause}
}
`)...)
}

// enrollmentForcedBusyInvoke parks the seeded journal in rollback mode behind an
// exclusive lock, then runs one child. The zero-wait bootstrap reads meet a real
// SQLITE_BUSY, and the child's cause trace is returned.
func enrollmentForcedBusyInvoke(t *testing.T, f explicitEnrollmentFixture, cfg adhoclease.Config, args ...string) ([]byte, []byte, error) {
	t.Helper()
	db, e := sql.Open("sqlite", cfg.Path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	if _, e = db.Exec("PRAGMA journal_mode=DELETE"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("BEGIN EXCLUSIVE"); e != nil {
		t.Fatal(e)
	}
	causePath := filepath.Join(t.TempDir(), "cause")
	f.setenv("GO_WEFT_ENROLL_CAUSE_TRACE", causePath)
	_, diag, err := f.invoke(t, args...)
	cause, _ := os.ReadFile(causePath)
	return cause, diag, err
}

func enrollmentCauseSites(t *testing.T, cause []byte) []string {
	t.Helper()
	_, rest, ok := bytes.Cut(cause, []byte("typed-cause: "))
	if !ok {
		return nil
	}
	line, _, _ := bytes.Cut(rest, []byte{'\n'})
	var root any
	if err := json.Unmarshal(line, &root); err != nil {
		t.Fatalf("invalid typed cause: %v: %s", err, cause)
	}
	var sites []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if site, ok := x["Site"].(string); ok && site != "" {
				sites = append(sites, site)
			}
			if children, ok := x["Children"].([]any); ok {
				for _, child := range children {
					walk(child)
				}
			}
		}
	}
	walk(root)
	return sites
}

func enrollmentPublicSignal(t *testing.T, diag []byte) (string, string) {
	t.Helper()
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Kind string `json:"error_kind"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(diag, &envelope); err != nil {
		t.Fatalf("invalid public diagnostic: %v: %s", err, diag)
	}
	return envelope.Error.Code, envelope.Error.Details.Kind
}

// TestAdhocEnrollBootstrapBusySite forces a real SQLITE_BUSY on the
// administrative first-use bootstrap and asserts the recorded cause names the
// return site. Before the site overlay the SQLite leaf carried an empty site.
func TestAdhocEnrollBootstrapBusySite(t *testing.T) {
	base := captureFixtureInputs()
	changes := map[string][]byte{}
	enrollmentFailureTraceOverlay(t, changes)
	enrollmentBootstrapSiteOverlay(t, changes)
	traceBinary := buildB1EnrollmentOverlay(t, base, changes)

	t.Run("site_named", func(t *testing.T) {
		f := newB1EnrollmentFixture(t, base)
		cfg := f.seed(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", traceBinary)
		cause, diag, err := enrollmentForcedBusyInvoke(t, f, cfg, "--rotate")
		enrollmentKind(t, nil, diag, err, "adhoc_enrollment_unavailable")
		sites := enrollmentCauseSites(t, cause)
		if len(sites) == 0 {
			t.Fatalf("SQLITE_BUSY leaf recorded no site: %s", cause)
		}
		if sites[0] != "H2" {
			t.Fatalf("SQLITE_BUSY leaf named site %q, want H2: %s", sites[0], cause)
		}
	})

	t.Run("public_outcome_unchanged", func(t *testing.T) {
		traced := newB1EnrollmentFixture(t, base)
		tracedCfg := traced.seed(t)
		traced.setenv("GO_WEFT_ENROLL_TEST_BINARY", traceBinary)
		_, tracedDiag, tracedErr := enrollmentForcedBusyInvoke(t, traced, tracedCfg, "--rotate")

		plain := newB1EnrollmentFixture(t, base)
		plainCfg := plain.seed(t)
		_, plainDiag, plainErr := enrollmentForcedBusyInvoke(t, plain, plainCfg, "--rotate")

		tracedCode, tracedKind := enrollmentPublicSignal(t, tracedDiag)
		plainCode, plainKind := enrollmentPublicSignal(t, plainDiag)
		if tracedCode != plainCode || tracedKind != plainKind {
			t.Fatalf("site overlay changed public outcome: traced=%s/%s plain=%s/%s", tracedCode, tracedKind, plainCode, plainKind)
		}
		if tracedErr == nil || plainErr == nil {
			t.Fatalf("forced busy must be refused: traced=%v plain=%v", tracedErr, plainErr)
		}
		if tracedErr.Error() != plainErr.Error() {
			t.Fatalf("site overlay changed exit status: traced=%v plain=%v", tracedErr, plainErr)
		}
	})
}
