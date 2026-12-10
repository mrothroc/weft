//go:build darwin || linux

package cli

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func scanFixtureRecordedRoot(t *testing.T, f *recoveryCommandFixture) string {
	t.Helper()
	root, recorded, err := admissionstore.New(filepath.Join(f.source, ".weft", "daemon.db")).RecordedAuthorityRoot(t.Context())
	if err != nil || !recorded {
		t.Fatalf("an authority opened by this host did not record its root: recorded=%v %v", recorded, err)
	}
	return root
}

func requireScanStep(t *testing.T, scan bindingScan, step string, wants ...string) {
	t.Helper()
	if scan.State != "unavailable" || scan.Step != step || len(scan.Rows) != 0 {
		t.Fatalf("want %s unavailable, got state=%s step=%s detail=%q", step, scan.State, scan.Step, scan.Detail)
	}
	for _, want := range wants {
		if !strings.Contains(scan.Detail, want) {
			t.Fatalf("%s detail %q does not contain %q", step, scan.Detail, want)
		}
	}
	t.Logf("binding scan step=%s detail=%s", step, scan.Detail)
}

func TestRetainedBindingScanNamesTheFailingStep(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	ctx := t.Context()
	recorded := scanFixtureRecordedRoot(t, f)
	if scan := scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture()); scan.State != "complete" || scan.Step != "" {
		t.Fatalf("control scan: %+v", scan)
	}

	other := filepath.Join(t.TempDir(), "other-authority")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.AuthorityEnv, other)
	quoted, err := json.Marshal(recorded)
	if err != nil {
		t.Fatal(err)
	}
	scan := scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture())
	requireScanStep(t, scan, "issuer_open", string(quoted), "recorded by the store", runtimepath.AuthorityEnv)

	if err := os.Chmod(recorded, 0750); err != nil {
		t.Fatal(err)
	}
	scan = scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture())
	if err := os.Chmod(recorded, 0700); err != nil {
		t.Fatal(err)
	}
	requireScanStep(t, scan, "issuer_open", "recorded root rejected")
	if strings.Contains(scan.Detail, recorded) {
		t.Fatalf("a rejected recorded root was suggested: %q", scan.Detail)
	}

	t.Setenv(runtimepath.AuthorityEnv, recorded)
	if scan := scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture()); scan.State != "complete" {
		t.Fatalf("the recorded root did not reach the issuer: %+v", scan)
	}
	t.Log("rerunning with the recorded root completed the scan")

	t.Setenv(runtimepath.AuthorityEnv, "relative-authority")
	requireScanStep(t, scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture()), "authority_config", "authority configuration")

	t.Setenv(runtimepath.AuthorityEnv, other)
	db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`DELETE FROM _dispatch_admission_meta WHERE key=?`, adhoclease.AuthorityRootKey); err != nil {
		t.Fatal(err)
	}
	issuers, err := os.ReadDir(recorded)
	if err != nil || len(issuers) != 1 {
		t.Fatalf("expected one issuer directory under the recorded root: %v", err)
	}
	issuerDigest := issuers[0].Name()
	requireScanStep(t, scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture()), "issuer_open", "authority root not recorded", issuerDigest)

	linked := t.TempDir()
	if err := os.Mkdir(filepath.Join(linked, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.source, ".weft", "daemon.db"), filepath.Join(linked, ".weft", "daemon.db")); err != nil {
		t.Fatal(err)
	}
	requireScanStep(t, scanRetainedBindings(ctx, linked, f.layout, runtimepath.Capture()), "journal_scope", "private regular file")

	t.Setenv(runtimepath.AuthorityEnv, recorded)
	if _, err := db.Exec(`ALTER TABLE adhoc_task_bindings RENAME TO adhoc_task_bindings_moved`); err != nil {
		t.Fatal(err)
	}
	requireScanStep(t, scanRetainedBindings(ctx, f.source, f.layout, runtimepath.Capture()), "inventory_read", "inventory could not be read")
}
