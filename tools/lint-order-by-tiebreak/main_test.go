package main

import (
	"os"
	"path/filepath"
	"testing"
)

func fixtureConfig() config {
	return config{waiverMarker: "order-by-tiebreak-allow:"}
}

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, source := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRealRepositoryPassesAndIsNonVacuous(t *testing.T) {
	root := filepath.Join("..", "..")
	report, err := scan(root, productionConfig)
	if err != nil {
		t.Fatalf("scan real repository: %v", err)
	}
	if report.filesParsed == 0 || report.clauses == 0 {
		t.Fatalf("real scan is vacuous: %+v", report)
	}
	if code := run(root, productionConfig); code != 0 {
		t.Fatalf("real repository guard exit = %d, want 0; report = %+v", code, report)
	}
}

func TestRejectsTimestampLeadingSingleKeys(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "bare", source: `package store; var query = "ORDER BY created_at"`},
		{name: "ascending", source: `package store; var query = "ORDER BY created_at ASC"`},
		{name: "descending", source: `package store; var query = "ORDER BY created_at DESC"`},
		{name: "null ordering", source: `package store; var query = "ORDER BY created_at DESC NULLS LAST"`},
		{name: "lowercase", source: `package store; var query = "order by updated_at desc"`},
		{name: "qualified", source: `package store; var query = "ORDER BY c.created_at ASC"`},
		{name: "last seen", source: `package store; var query = "ORDER BY last_seen DESC"`},
		{
			name: "appended clause literal",
			source: `package store
func list() {
	query := "SELECT id FROM tasks"
	query += " ORDER BY created_at DESC"
	_ = query
}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeFixture(t, map[string]string{"store.go": tt.source})
			if code := run(root, fixtureConfig()); code != 1 {
				t.Fatalf("guard exit = %d, want violation exit 1", code)
			}
		})
	}
}

func TestAcceptsConformingShapes(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "rowid ascending", source: `package store; var query = "ORDER BY created_at ASC, rowid ASC"`},
		{name: "id descending", source: `package store; var query = "ORDER BY created_at DESC, id DESC"`},
		{name: "migration ledger", source: `package store; var query = "ORDER BY applied_at, name"`},
		{name: "timestamp not leading", source: `package store; var query = "ORDER BY priority DESC, created_at, id"`},
		{name: "aggregate", source: `package store; var query = "ORDER BY SUM(cost_usd) DESC"`},
		{name: "qualified aggregate", source: `package store; var query = "GROUP BY %s ORDER BY SUM(c.cost_usd) DESC"`},
		{
			name: "formatted four placeholders",
			source: `package store
import "fmt"
func list() {
	query := fmt.Sprintf(" ORDER BY %s %s, %s %s", "created_at", "DESC", "id", "DESC")
	_ = query
}`,
		},
		{name: "formatted two keys", source: `package store; var query = " ORDER BY %s DESC, %s DESC"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeFixture(t, map[string]string{"store.go": tt.source})
			if code := run(root, fixtureConfig()); code != 0 {
				t.Fatalf("guard exit = %d, want 0", code)
			}
		})
	}
}

func TestTimestampShapeNormalization(t *testing.T) {
	for _, key := range []string{
		"created_at ASC",
		"c.updated_at desc",
		"created_at DESC NULLS LAST",
		"created_at ASC NULLS FIRST",
		"created_at NULLS LAST",
		"c.updated_at DESC NULLS LAST",
		`"changed_at"`,
		"`logged_at` DESC",
		"[last_seen] ASC",
		"last_seen",
		"event_time",
		"event_timestamp",
		"event_date",
	} {
		if !timestampShaped(key) {
			t.Errorf("timestampShaped(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"priority DESC", "name", "name DESC NULLS LAST", "SUM(cost_usd) DESC", "%s DESC"} {
		if timestampShaped(key) {
			t.Errorf("timestampShaped(%q) = true, want false", key)
		}
	}
}

func TestFinalComponentAndCamelCase(t *testing.T) {
	for _, key := range []string{
		"createdAt",
		"lastSeen",
		"eventTime",
		"c.createdAt DESC",
		"`updatedAt`",
	} {
		if !timestampShaped(key) {
			t.Errorf("timestampShaped(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"updatedBy", "mandate"} {
		if timestampShaped(key) {
			t.Errorf("timestampShaped(%q) = true, want false", key)
		}
	}
	// These forms are intentionally excluded as documented by finalComponent.
	for _, key := range []string{"createdAt2", "eventISODate"} {
		if timestampShaped(key) {
			t.Errorf("timestampShaped(%q) = true, want false", key)
		}
	}
}

func TestTrimIdentifierQuotesPreservesInteriorSpaces(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{value: `"  weird  "`, want: "  weird  "},
		{value: "[col]", want: "col"},
		{value: `[ "col" ]`, want: "col"},
		{value: "`created_at`", want: "created_at"},
		{value: "created_at", want: "created_at"},
	}
	for _, tt := range tests {
		if got := trimIdentifierQuotes(tt.value); got != tt.want {
			t.Errorf("trimIdentifierQuotes(%q) = %q, want %q", tt.value, got, tt.want)
		}
	}
}

func TestToolSourceDoesNotManufactureClause(t *testing.T) {
	report, err := scan(".", productionConfig)
	if err != nil {
		t.Fatalf("scan tool source: %v", err)
	}
	if report.clauses != 0 {
		t.Fatalf("tool source manufactured %d ordering clause(s): %+v", report.clauses, report)
	}
}

func TestClauseExtractionTerminators(t *testing.T) {
	tests := []struct {
		name    string
		literal string
	}{
		{name: "limit", literal: "ORDER BY created_at DESC LIMIT ?"},
		{name: "offset", literal: "ORDER BY updated_at OFFSET ?"},
		{name: "semicolon", literal: "ORDER BY changed_at; SELECT 1"},
		{name: "closing parenthesis", literal: "(SELECT id FROM tasks ORDER BY created_at)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := "package store\nvar query = " + "`" + tt.literal + "`" + "\n"
			root := writeFixture(t, map[string]string{"store.go": source})
			if code := run(root, fixtureConfig()); code != 1 {
				t.Fatalf("guard exit = %d, want violation exit 1", code)
			}
		})
	}
}

func TestWaiverRequiresReason(t *testing.T) {
	t.Run("previous line suppresses violation", func(t *testing.T) {
		root := writeFixture(t, map[string]string{
			"store.go": `package store
// order-by-tiebreak-allow: runtime key is guaranteed unique by the caller
var query = "ORDER BY created_at DESC"
`,
		})
		if code := run(root, fixtureConfig()); code != 0 {
			t.Fatalf("guard exit = %d, want 0", code)
		}
	})
	t.Run("inline suppresses violation", func(t *testing.T) {
		root := writeFixture(t, map[string]string{
			"store.go": `package store
var query = "ORDER BY created_at DESC" // order-by-tiebreak-allow: fixture-only dynamic suffix
`,
		})
		if code := run(root, fixtureConfig()); code != 0 {
			t.Fatalf("guard exit = %d, want 0", code)
		}
	})
	t.Run("reasonless waiver fails", func(t *testing.T) {
		root := writeFixture(t, map[string]string{
			"store.go": `package store
// order-by-tiebreak-allow:
var query = "ORDER BY created_at DESC"
`,
		})
		if code := run(root, fixtureConfig()); code != 2 {
			t.Fatalf("guard exit = %d, want invalid-waiver exit 2", code)
		}
	})
}

func TestVacuousTreesFailLoud(t *testing.T) {
	t.Run("no Go files", func(t *testing.T) {
		if code := run(t.TempDir(), fixtureConfig()); code != 2 {
			t.Fatalf("guard exit = %d, want vacuous exit 2", code)
		}
	})
	t.Run("no ordering clauses", func(t *testing.T) {
		root := writeFixture(t, map[string]string{"clean.go": "package clean\nvar query = \"SELECT 1\"\n"})
		if code := run(root, fixtureConfig()); code != 2 {
			t.Fatalf("guard exit = %d, want vacuous exit 2", code)
		}
	})
}
