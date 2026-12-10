package sqlite

import (
	"bytes"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
)

// These existing computed sinks take their statement from literal DDL slices,
// the create-only dispatch and trigger builders, or (for the timestamp update)
// a previously prepared statement. Their producers are scanned independently
// for destructive SQL. New computed sinks require an explicit review.
var reviewedComputedMigrationSQL = map[string]string{
	"addCheckpointEngineColumns":     "col.ddl",
	"checkDispatchSchema":            "statement",
	"installDecisionMigrationFences": "missing.String()",
	"migrateTaskReleaseHistory":      "statement",
	"migrateV31ToV32":                "s",
	"migrateV52ToV53":                "column.ddl",
	"migrateV58ToV59":                "statement",
	"migrateV59ToV60":                "statement",
	"migrateV60ToV61":                "column.ddl",
	"normalizeTimestampColumn":       "u.newValue",
}

var migrationSQLPrefix = regexp.MustCompile(`(?i)^(ALTER|CREATE|DELETE|DROP|INSERT|PRAGMA|REPLACE|UPDATE|WITH)\b`)

var migrationSQLToken = regexp.MustCompile("(?s)--[^\\n]*|/\\*.*?\\*/|'(?:''|[^'])*'|\"(?:\"\"|[^\"])*\"|`(?:``|[^`])*`|\\[[^]]*\\]|[A-Za-z_][A-Za-z_0-9]*|;|\\S")

func isDestructiveMigrationSQL(query string) bool {
	var tokens []string
	for _, word := range migrationSQLToken.FindAllString(query, -1) {
		switch {
		case strings.HasPrefix(word, "--"), strings.HasPrefix(word, "/*"):
			continue
		case word == ";":
			if dropsMigrationTable(tokens) {
				return true
			}
			tokens = nil
		default:
			tokens = append(tokens, strings.ToUpper(word))
		}
	}
	return dropsMigrationTable(tokens)
}

func dropsMigrationTable(tokens []string) bool {
	if len(tokens) < 2 {
		return false
	}
	if tokens[0] == "DROP" && (tokens[1] == "TABLE" || tokens[1] == "VIRTUAL") {
		return true
	}
	if tokens[0] == "ALTER" && tokens[1] == "TABLE" {
		for i := 3; i < len(tokens); i++ {
			if tokens[i] == "DROP" {
				return true
			}
		}
	}
	return false
}

func TestMigrationTableEffectsDeclareDestructiveSQL(t *testing.T) {
	for _, sample := range []struct {
		sql   string
		drops bool
	}{
		{"DROP TABLE IF EXISTS ", true},
		{"CREATE INDEX x ON t(id); /* comment */ drop TABLE t", true},
		{"ALTER TABLE main.\"tasks\" DROP COLUMN old", true},
		{"ALTER TABLE t ADD COLUMN note TEXT DEFAULT 'DROP TABLE x'", false},
		{"DROP TRIGGER IF EXISTS legacy; -- DROP TABLE y", false},
	} {
		if got := isDestructiveMigrationSQL(sample.sql); got != sample.drops {
			t.Errorf("classification of %q = %v, want %v", sample.sql, got, sample.drops)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	functions := map[string]*ast.FuncDecl{}
	values := map[string]ast.Expr{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					functions[decl.Name.Name] = decl
				}
			case *ast.GenDecl:
				if decl.Tok != token.CONST && decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					spec := spec.(*ast.ValueSpec)
					for i, name := range spec.Names {
						if i < len(spec.Values) {
							values[name.Name] = spec.Values[i]
						}
					}
				}
			}
		}
	}
	var prefix func(ast.Expr, int) string
	prefix = func(expr ast.Expr, depth int) string {
		if depth > 24 {
			return ""
		}
		switch expr := expr.(type) {
		case *ast.BasicLit:
			value, _ := strconv.Unquote(expr.Value)
			return value
		case *ast.BinaryExpr:
			if expr.Op == token.ADD {
				return prefix(expr.X, depth+1) + prefix(expr.Y, depth+1)
			}
		case *ast.Ident:
			return prefix(values[expr.Name], depth+1)
		case *ast.ParenExpr:
			return prefix(expr.X, depth+1)
		case *ast.CallExpr:
			if selector, ok := expr.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Sprintf" && len(expr.Args) != 0 {
				return prefix(expr.Args[0], depth+1)
			}
		}
		return ""
	}
	destructive := func(root string, verifyComputed bool) token.Position {
		seen := map[ast.Node]bool{}
		var position token.Position
		var walk func(string, ast.Node)
		walk = func(function string, n ast.Node) {
			if n == nil || position.IsValid() || seen[n] {
				return
			}
			seen[n] = true
			ast.Inspect(n, func(node ast.Node) bool {
				if position.IsValid() {
					return false
				}
				if expr, ok := node.(ast.Expr); ok && isDestructiveMigrationSQL(prefix(expr, 0)) {
					position = fset.Position(expr.Pos())
					return false
				}
				if call, ok := node.(*ast.CallExpr); ok && verifyComputed {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						var index int
						switch sel.Sel.Name {
						case "Exec", "Prepare":
						case "ExecContext", "PrepareContext":
							index = 1
						default:
							index = -1
						}
						if index >= 0 && index < len(call.Args) && !migrationSQLPrefix.MatchString(strings.TrimSpace(prefix(call.Args[index], 0))) {
							var query bytes.Buffer
							if err := format.Node(&query, fset, call.Args[index]); err != nil {
								t.Fatal(err)
							}
							if reviewedComputedMigrationSQL[function] != query.String() {
								t.Errorf("migration %s has an unclassified computed SQL expression %q at %s", root, query.String(), fset.Position(call.Pos()))
							}
						}
					}
				}
				if _, ok := node.(*ast.SelectorExpr); ok {
					// A package selector such as errors.New is distinct from
					// the similarly named local store constructor.
					return false
				}
				if id, ok := node.(*ast.Ident); ok {
					if fn := functions[id.Name]; fn != nil {
						walk(fn.Name.Name, fn.Body)
					}
					if val := values[id.Name]; val != nil {
						walk(function, val)
					}
				}
				return true
			})
		}
		if functions[root] == nil {
			t.Fatalf("migration source function not found: %s", root)
		}
		walk(root, functions[root].Body)
		return position
	}
	seenTransitions := make(map[int]bool)
	for _, step := range migrationSteps {
		if seenTransitions[step.from] || step.to != step.from+1 {
			t.Errorf("invalid or duplicate schema migration %d → %d", step.from, step.to)
		}
		seenTransitions[step.from] = true
		if step.effect != preservesTables && step.effect != dropsOrRebuildsTables {
			t.Errorf("migration %d → %d lacks a recognized table-effect declaration", step.from, step.to)
		}
	}
	for _, work := range []struct {
		function string
		effect   migrationTableEffect
	}{
		{"preparePreDispatchMigration", preDispatchSchemaWork.effect},
		{"rebuildLegacyTaskSchema", legacyTaskSchemaWork.effect},
	} {
		if pos := destructive(work.function, work.effect == preservesTables); pos.IsValid() && work.effect != dropsOrRebuildsTables {
			t.Errorf("migration work %s disagrees with destructive SQL at %s", work.function, pos)
		}
	}
	for _, step := range migrationSteps {
		if step.exec == nil {
			continue
		}
		fullName := runtime.FuncForPC(reflect.ValueOf(step.exec).Pointer()).Name()
		pos := destructive(fullName[strings.LastIndex(fullName, ".")+1:], step.effect == preservesTables)
		if pos.IsValid() && step.effect != dropsOrRebuildsTables {
			t.Errorf("migration %d → %d preservesTables declaration disagrees with destructive SQL at %s", step.from, step.to, pos)
		}
	}
}

func TestSchemaMigrationAdmissionRechecksInstalledOwner(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	if _, err := store.db.Exec("UPDATE _weft_meta SET value='39' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := checkDecisionMigrationOpen(store.db); err != nil {
		t.Fatalf("ordinary preflight: %v", err)
	}

	writer, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback() })
	// Model an owner marker change between ordinary preflight and reserved
	// admission. The check must read on the same native connection as the work.
	if _, err := writer.Exec("DROP TABLE decision_migration_control"); err != nil {
		t.Fatal(err)
	}
	_, err = store.admitSchemaMigration(schemaMigrationOpen{context: ctx, beforeWAL: true}, writer)
	var blocked *sqliteguard.MaintenanceError
	if !errors.As(err, &blocked) {
		t.Fatalf("reserved admission ignored disappearing installed owner: %v", err)
	}
	files, err := filepath.Glob(store.dbPath + ".pre-migration-*.backup")
	if err != nil || len(files) != 0 {
		t.Fatalf("reserved owner refusal published backups %v: %v", files, err)
	}
}
