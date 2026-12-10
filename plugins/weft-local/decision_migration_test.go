package weftlocal

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDecisionMigrationPublicOwnerIsMetadataOnly(t *testing.T) {
	p := testPlugin(t)
	s := p.store.(*sqlite.SQLiteStore)
	var seq int
	var name, path string
	if err := s.DB().QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(path)
	namespace, err := sqlite.NewSQLiteTaskLeaser(s.DB(), "fixture", nil).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan := MigrationPlan{ID: "maintenance", SourceFingerprint: strings.Repeat("a", 64), ProviderNamespace: namespace, RepoRoot: root, Mappings: []MigrationMapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}}}
	plan.MappingDigest, err = sqliteguard.MappingDigest(plan.Mappings)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := OpenDecisionMigrationOwner(path, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if _, ok := owner.(storage.Store); ok {
		t.Fatal("administrative port exposed domain store")
	}
	session, err := owner.BeginDecisionMigration(t.Context(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := session.(storage.Store); ok {
		t.Fatal("permit exposed domain writes")
	}
	if err = session.Record(t.Context(), storage.DecisionMigrationRecord{Kind: "intent", SourceIdentity: "source", SourceID: "pause", DecisionID: "question", Original: json.RawMessage(`{"preserved":true}`)}); err != nil {
		t.Fatal(err)
	}
}
