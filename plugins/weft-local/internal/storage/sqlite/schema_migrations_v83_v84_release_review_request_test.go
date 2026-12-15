package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// releaseReviewAttemptsV83DDL is the release_review_attempts table exactly as
// it stood when the plugin's SchemaVersion was 83, lifted verbatim from commit
// 18acfff56 at plugins/weft-local/internal/storage/sqlite/schema_migrations_v81_v82_release_review.go.
// It is deliberately NOT derived from the v83->v84 migration's own DDL: it has
// no request_json column, so the upgrade test exercises the ALTER path rather
// than a shape both the fixture and the migration already carry.
const releaseReviewAttemptsV83DDL = `CREATE TABLE release_review_attempts (
	sequence INTEGER PRIMARY KEY,
	attempt_id TEXT NOT NULL UNIQUE CHECK(attempt_id<>''),
	project_id TEXT NOT NULL CHECK(project_id<>''),
	release_id TEXT NOT NULL CHECK(release_id<>''),
	slot TEXT NOT NULL CHECK(slot<>''),
	owner_plugin_id TEXT NOT NULL CHECK(owner_plugin_id<>''),
	owner_source TEXT NOT NULL CHECK(owner_source<>''),
	owner_component TEXT NOT NULL CHECK(owner_component<>''),
	adapter_version TEXT NOT NULL DEFAULT '',
	config_sha256 TEXT NOT NULL DEFAULT '',
	policy_sha256 TEXT NOT NULL DEFAULT '',
	request_sha256 TEXT NOT NULL DEFAULT '',
	input_digest TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL CHECK(state IN ('admitted','bound','finalized')),
	result_id TEXT,
	reused_from TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
)`

// releasedReleaseReviewRequestFixture builds a store at the schema head
// immediately before this step (v83: the continuation step) by walking the
// migration registry over the released v71 fixture, then installing the
// historical v83 release-review tables (no request_json) and the v82->v83
// continuation step. It is derived from schema.go's git history, never from the
// new DDL.
func releasedReleaseReviewRequestFixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	db := releasedProcessSchema71(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range migrationSteps {
		if step.from < 71 || step.to >= releaseReviewSchemaVersion {
			continue
		}
		if err := step.exec(tx); err != nil {
			t.Fatalf("migrate released fixture %d->%d: %v", step.from, step.to, err)
		}
	}
	// The historical v81->v82 step created these tables without request_json.
	if _, err := tx.Exec(releaseReviewAttemptsV83DDL + ";\n" + releaseReviewAttemptsIndexDDL + "\n" + releaseReviewDecisionsTableDDL + ";\n" + releaseReviewDecisionsIndexDDL); err != nil {
		t.Fatalf("install historical release review schema: %v", err)
	}
	for _, step := range migrationSteps {
		if step.from < releaseReviewSchemaVersion || step.to >= releaseReviewRequestSchemaVersion {
			continue
		}
		if err := step.exec(tx); err != nil {
			t.Fatalf("migrate released fixture %d->%d: %v", step.from, step.to, err)
		}
	}
	if _, err := tx.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, releaseReviewRequestSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

// canonicalReviewRequest builds the digest-canonical V1 request bytes: compact
// JSON in declaration order with input_id omitted, the exact bytes the
// reviewer package's Digest hashes. It returns those bytes and the digest.
func canonicalReviewRequest(t *testing.T, releaseID, guidance string) ([]byte, string) {
	t.Helper()
	owner := reviewer.Provider{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"}
	req := reviewer.Request{
		Version:    1,
		ProjectID:  "p",
		ReleaseID:  releaseID,
		BaseRef:    strings.Repeat("a", 40),
		HeadCommit: strings.Repeat("b", 40),
		Root:       "/project",
		Roster: reviewer.Roster{
			TaskIDs: []string{"t1"},
			Files:   []reviewer.File{{Path: "a.go", Status: "M", Bytes: 0, SHA256: strings.Repeat("e", 64)}},
		},
		Guidance: guidance,
		Focus:    "all",
		Reviewer: reviewer.Reviewer{
			ID: "reader", TrustKind: "external", Owner: owner, Provider: owner,
			AdapterVersion: "1", ConfigSHA256: strings.Repeat("c", 64),
			ReviewerID: "observer", Model: "model-b",
		},
		PolicySHA256: strings.Repeat("d", 64),
	}
	digest, err := req.Digest()
	if err != nil {
		t.Fatalf("digest canonical request: %v", err)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal canonical request: %v", err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatal("canonical request bytes do not hash to the request digest")
	}
	return raw, digest
}

func TestReleaseReviewRequestMigrationUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "release-review-request.db")
	db := releasedReleaseReviewRequestFixture(t, path)

	before := tableNames(t, db)
	if columnNameSet(pragmaTableColumns(t, db, "release_review_attempts"))["request_json"] {
		t.Fatal("v83 fixture unexpectedly carries request_json")
	}
	seedSentinelRow(t, db, "review_results", reviewResultsSentinelSpec)
	seededCols := pragmaTableColumns(t, db, "review_results")

	// Existing attempt rows in each lifecycle state.
	for _, row := range []struct {
		attempt, slot, state, digest string
		result                       any
	}{
		{"a-admitted", "static", "admitted", "", nil},
		{"a-bound", "codex", "bound", "digest-bound", nil},
		{"a-finalized", "attest", "finalized", "digest-final", "r-final"},
	} {
		if _, err := db.Exec(`INSERT INTO release_review_attempts
			(attempt_id,project_id,release_id,slot,owner_plugin_id,owner_source,owner_component,adapter_version,config_sha256,policy_sha256,request_sha256,input_digest,state,result_id,reused_from,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			row.attempt, "p", "r1", row.slot, "weft-local", "bundled", "gates", "1", "cfg", "pol",
			row.digest, row.digest, row.state, row.result, "", "2026-01-01T00:00:00.000000000Z", "2026-01-01T00:00:00.000000000Z"); err != nil {
			t.Fatalf("seed attempt %s: %v", row.attempt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatalf("upgrade through production opener: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	var version int
	if err := upgraded.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion || RegisteredSchemaVersion() != version {
		t.Fatalf("upgrade schema version=%d registered=%d err=%v, want %d", version, RegisteredSchemaVersion(), err, SchemaVersion)
	}

	// Every pre-existing table survives.
	after := tableNames(t, upgraded.db)
	for name := range before {
		if !after[name] {
			t.Errorf("pre-existing table %s disappeared", name)
		}
	}
	for _, name := range []string{"release_review_attempts", "release_review_decisions", "run_continuations"} {
		if !after[name] {
			t.Fatalf("predecessor or new table %s is missing", name)
		}
	}

	// The seeded review_results row and every column survive, checked from
	// PRAGMA-derived columns rather than a hand-written list.
	cols := pragmaTableColumns(t, upgraded.db, "review_results")
	assertColumnTuplesMatch(t, "review_results upgraded vs seeded", seededCols, cols)
	var rows int
	if err := upgraded.db.QueryRow("SELECT count(*) FROM review_results").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("review_results rows=%d err=%v, want 1", rows, err)
	}

	// The prior attempt rows survive with no stored request: scope unknown.
	ctx := context.Background()
	for _, tc := range []struct {
		slot, state, digest string
	}{
		{"static", "admitted", ""},
		{"codex", "bound", "digest-bound"},
		{"attest", "finalized", "digest-final"},
	} {
		got, err := upgraded.LatestReleaseReviewAttempt(ctx, "r1", tc.slot)
		if err != nil || got == nil {
			t.Fatalf("read back %s attempt: %+v err=%v", tc.slot, got, err)
		}
		if got.State != tc.state || got.InputDigest != tc.digest {
			t.Fatalf("%s attempt changed: %+v", tc.slot, got)
		}
		if got.RequestJSON != nil {
			t.Fatalf("%s legacy attempt carries a request: %q", tc.slot, got.RequestJSON)
		}
	}

	// The new column is present, last, and nullable TEXT.
	newCol := pragmaTableColumns(t, upgraded.db, "release_review_attempts")
	last := newCol[len(newCol)-1]
	if last.name != "request_json" || !strings.EqualFold(last.colType, "TEXT") || last.notNull || last.hasDefault || last.pk {
		t.Fatalf("request_json column = %s, want last nullable TEXT", last)
	}

	t.Run("bad successor refused", func(t *testing.T) {
		badRoot := t.TempDir()
		badPath := filepath.Join(badRoot, "bad.db")
		bad := releasedReleaseReviewRequestFixture(t, badPath)
		if _, err := bad.Exec(`ALTER TABLE release_review_attempts ADD COLUMN request_json INTEGER`); err != nil {
			t.Fatal(err)
		}
		if err := bad.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err := New(badPath, badRoot, false); err == nil {
			_ = s.Close()
			t.Fatal("incompatible request_json column was accepted")
		}
	})

	t.Run("known successor accepted", func(t *testing.T) {
		goodRoot := t.TempDir()
		goodPath := filepath.Join(goodRoot, "good.db")
		good := releasedReleaseReviewRequestFixture(t, goodPath)
		if _, err := good.Exec(`ALTER TABLE release_review_attempts ADD COLUMN request_json TEXT`); err != nil {
			t.Fatal(err)
		}
		if err := good.Close(); err != nil {
			t.Fatal(err)
		}
		s, err := New(goodPath, goodRoot, false)
		if err != nil {
			t.Fatalf("known successor refused: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if !columnNameSet(pragmaTableColumns(t, s.db, "release_review_attempts"))["request_json"] {
			t.Fatal("known successor lost request_json")
		}
	})
}

func TestReleaseReviewRequestMigrationReopen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "reopen.db")
	db := releasedReleaseReviewRequestFixture(t, path)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	first, err := New(path, root, false)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	cols := pragmaTableColumns(t, first.db, "release_review_attempts")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := New(path, root, false)
	if err != nil {
		t.Fatalf("reopen with no further migration: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if got := pragmaTableColumns(t, second.db, "release_review_attempts"); !reflect.DeepEqual(cols, got) {
		t.Fatalf("reopen changed columns: first=%v second=%v", columnNames(cols), columnNames(got))
	}
}

func TestReleaseReviewBindStoresCanonicalRequest(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	admitted := admitTestAttempt(t, store, "r1", "static")
	raw, digest := canonicalReviewRequest(t, "r1", "Check bounds")
	bound, err := store.BindReleaseReviewAttemptScope(ctx, admitted.AttemptID, raw, digest)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if !bytes.Equal(bound.RequestJSON, raw) {
		t.Fatalf("stored request = %q, want %q", bound.RequestJSON, raw)
	}
	if bound.RequestSHA256 != digest || bound.InputDigest != digest {
		t.Fatalf("bound digests = %q/%q, want %q", bound.RequestSHA256, bound.InputDigest, digest)
	}
	sum := sha256.Sum256(bound.RequestJSON)
	if hex.EncodeToString(sum[:]) != bound.RequestSHA256 {
		t.Fatalf("sha256(stored bytes) = %s, want request_sha256 %s", hex.EncodeToString(sum[:]), bound.RequestSHA256)
	}

	// A request that does not hash to its digest is refused and leaves the
	// attempt admitted.
	other := admitTestAttempt(t, store, "r1", "codex")
	if _, err := store.BindReleaseReviewAttemptScope(ctx, other.AttemptID, []byte(`{"version":1}`), digest); err == nil {
		t.Fatal("mismatched request digest was accepted")
	}
	latest, err := store.LatestReleaseReviewAttempt(ctx, "r1", "codex")
	if err != nil || latest == nil {
		t.Fatalf("latest codex attempt: %+v err=%v", latest, err)
	}
	if latest.State != model.ReleaseReviewAttemptAdmitted || latest.InputDigest != "" || latest.RequestJSON != nil {
		t.Fatalf("refused bind changed the attempt: %+v", latest)
	}

	// A second bind still refuses.
	if _, err := store.BindReleaseReviewAttemptScope(ctx, admitted.AttemptID, raw, digest); err == nil {
		t.Fatal("second bind was accepted")
	}
}

func TestReleaseReviewRequestFreshStoreParity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "parity.db")
	db := releasedReleaseReviewRequestFixture(t, path)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	fresh := newTestStore(t)
	upgradedCols := pragmaTableColumns(t, upgraded.db, "release_review_attempts")
	freshCols := pragmaTableColumns(t, fresh.db, "release_review_attempts")
	assertColumnTuplesMatch(t, "release_review_attempts fresh vs upgraded", freshCols, upgradedCols)
	if !reflect.DeepEqual(columnNames(freshCols), columnNames(upgradedCols)) {
		t.Fatalf("fresh/upgraded column order differs: fresh=%v upgraded=%v", columnNames(freshCols), columnNames(upgradedCols))
	}
}
