package main

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// The self-tests run the scanner against synthetic trees so the guard's firing
// behavior is proven without depending on (or polluting) the real repo layout
// or the real production schema (the offender is injected into a fixture, per
// the acceptance criteria). A separate guardrail test scans the REAL tree and
// asserts it is clean.

// fixtureContexts mirrors the SHAPE of the production `contexts` map but points
// at synthetic fixture directories. Table names match production so the
// offender fixture is meaningful (a `quests` table in the SDLC context).
func fixtureContexts() []contextSpec {
	return []contextSpec{
		{
			dir:     "internal/quest",
			owner:   "core",
			db:      "quest.db",
			allowed: set("_quest_meta", "quests", "strands", "quest_journal"),
		},
		{
			dir:     "internal/daemon/escalation",
			owner:   "core",
			db:      "daemon.db",
			allowed: set("escalations"),
		},
		{
			dir:     "plugins/weft-local/internal/storage/sqlite",
			owner:   "weft-local plugin",
			db:      "sdlc.db",
			allowed: set("_weft_meta", "projects", "tasks", "work_sessions"),
		},
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// scanFixture runs every fixtureContext against a synthetic tree and returns
// the aggregated violations and the vacuous-context list.
func scanFixture(t *testing.T, files map[string]string) (violations []tableDecl, vacuous []string) {
	t.Helper()
	root := writeTree(t, files)
	for _, spec := range fixtureContexts() {
		found, v, err := scanContext(root, spec)
		if err != nil {
			t.Fatalf("scanContext(%s): %v", spec.dir, err)
		}
		if len(found) == 0 {
			vacuous = append(vacuous, spec.dir)
		}
		violations = append(violations, v...)
	}
	return violations, vacuous
}

// cleanQuestSrc / cleanSDLCSrc / cleanDaemonSrc are minimal fixtures that keep
// each context non-vacuous so a test can focus on one offending file.
const cleanQuestSrc = "package quest\n\nvar schema = `\nCREATE TABLE IF NOT EXISTS _quest_meta (key TEXT);\nCREATE TABLE IF NOT EXISTS quests (id TEXT PRIMARY KEY);\nCREATE TABLE IF NOT EXISTS strands (id TEXT, quest_id TEXT REFERENCES quests(id));\nCREATE TABLE IF NOT EXISTS quest_journal (id TEXT, quest_id TEXT REFERENCES quests(id));\n`\n"

const cleanDaemonSrc = "package escalation\n\nconst escalationSchema = `\nCREATE TABLE IF NOT EXISTS escalations (id TEXT PRIMARY KEY);\n`\n"

const cleanSDLCSrc = "package sqlite\n\nvar schema = `\nCREATE TABLE IF NOT EXISTS _weft_meta (key TEXT);\nCREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY);\nCREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY);\nCREATE TABLE IF NOT EXISTS work_sessions (id TEXT PRIMARY KEY);\n`\n"

// baseline returns the three clean fixtures so tests can override one file.
func baseline() map[string]string {
	return map[string]string{
		"internal/quest/schema.go":                             cleanQuestSrc,
		"internal/daemon/escalation/store.go":                  cleanDaemonSrc,
		"plugins/weft-local/internal/storage/sqlite/schema.go": cleanSDLCSrc,
	}
}

// TestRejectsOffender_QuestTableInSDLCSchema is the acceptance-criteria
// offender: a quest table (`quests`) declared inside the SDLC schema source
// must be rejected as exactly one ownership violation.
func TestRejectsOffender_QuestTableInSDLCSchema(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/schema.go"] = cleanSDLCSrc +
		"\nvar offender = `CREATE TABLE IF NOT EXISTS quests (id TEXT PRIMARY KEY);`\n"

	violations, vacuous := scanFixture(t, files)
	if len(vacuous) != 0 {
		t.Fatalf("unexpected vacuous contexts: %v", vacuous)
	}
	if len(violations) != 1 {
		t.Fatalf("want exactly 1 ownership violation for a quest table in the SDLC schema, got %d: %+v", len(violations), violations)
	}
	if violations[0].name != "quests" {
		t.Fatalf("want the violation to name %q, got %q", "quests", violations[0].name)
	}
	if violations[0].dir != "plugins/weft-local/internal/storage/sqlite" {
		t.Fatalf("want the violation attributed to the SDLC context, got %q", violations[0].dir)
	}
}

// TestPassesOnCleanTree is the acceptance-criteria clean case: each context
// declares only its own tables -> zero violations.
func TestPassesOnCleanTree(t *testing.T) {
	violations, vacuous := scanFixture(t, baseline())
	if len(vacuous) != 0 {
		t.Fatalf("clean tree must not be vacuous, got %v", vacuous)
	}
	if len(violations) != 0 {
		t.Fatalf("clean tree must have zero violations, got %+v", violations)
	}
}

// TestSkipsTransientRebuildTemp: a within-migration rebuild scaffold table is
// not owned schema and must not fire even though its name is not in the
// allowlist.
func TestSkipsTransientRebuildTemp(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/migration.go"] =
		"package sqlite\n\nvar mig = `CREATE TABLE _tasks_v24_rebuild (id TEXT);`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("transient _..._rebuild temp table must be skipped, got %+v", violations)
	}
}

// TestSkipsTestFiles: an offender in a _test.go file is not schema source and
// must be ignored (mirrors cutover_test.go carrying legacy-source fixtures).
func TestSkipsTestFiles(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/legacy_test.go"] =
		"package sqlite\n\nvar legacy = `CREATE TABLE quests (id TEXT);`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("_test.go offenders must be ignored, got %+v", violations)
	}
}

// TestSkipsGenerated: a generated file offender must be ignored.
func TestSkipsGenerated(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/schema.gen.go"] =
		"package sqlite\n\nvar gen = `CREATE TABLE quests (id TEXT);`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("generated-file offenders must be ignored, got %+v", violations)
	}
}

// TestSkipsSqlitetestDir: the sqlitetest test-support package must be skipped.
func TestSkipsSqlitetestDir(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/sqlitetest/sqlitetest.go"] =
		"package sqlitetest\n\nvar bypass = `CREATE TABLE _tasks_force (id TEXT);`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("sqlitetest dir must be skipped, got %+v", violations)
	}
}

// TestSkipsDynamicPercentName: a fmt-templated `CREATE TABLE ... %s` has no
// literal table name and must not fire (the generic entity-vertical mechanism).
func TestSkipsDynamicPercentName(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/entity_store.go"] =
		"package sqlite\n\nvar tmpl = `CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY)`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("dynamic %%s table name must not fire, got %+v", violations)
	}
}

// TestIgnoresCreateTableInComment proves AST-literal scoping: a `// CREATE
// TABLE quests` comment is not a string literal and must not fire. This is the
// key advantage over a raw line-grep.
func TestIgnoresCreateTableInComment(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/notes.go"] =
		"package sqlite\n\n// CREATE TABLE quests (id TEXT) -- historical note, do not fire\nvar _ = 0\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("CREATE TABLE inside a comment must not fire, got %+v", violations)
	}
}

// TestIgnoresFKReference: a cross-context FK `REFERENCES quests(id)` inside a
// legitimately-owned SDLC table must not be mistaken for a quests declaration.
func TestIgnoresFKReference(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/schema.go"] = "package sqlite\n\nvar schema = `\n" +
		"CREATE TABLE IF NOT EXISTS _weft_meta (key TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY);\n" +
		"CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, quest_id TEXT REFERENCES quests(id));\n" +
		"CREATE TABLE IF NOT EXISTS work_sessions (id TEXT PRIMARY KEY);\n`\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("an FK REFERENCES to another context's table must not fire, got %+v", violations)
	}
}

// TestAllowTokenSuppresses: a load-bearing exception on the same line is
// suppressed by the escape token.
func TestAllowTokenSuppresses(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/exception.go"] =
		"package sqlite\n\nvar x = `CREATE TABLE quests (id TEXT)` // weft:allow-table-ownership KB: selftest fixture\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("allow-token line must be suppressed, got %+v", violations)
	}
}

// TestAllowTokenSuppressesMultilineLiteral: for a multi-line raw-string schema
// the suppressing comment necessarily sits on a line AFTER the DDL text (a Go
// comment cannot live inside a raw string). The token must still suppress the
// offender because it falls within the enclosing literal's line span. This is
// the multi-line-literal correctness fix.
func TestAllowTokenSuppressesMultilineLiteral(t *testing.T) {
	files := baseline()
	files["plugins/weft-local/internal/storage/sqlite/exception.go"] = "package sqlite\n\n" +
		"var x = `\n" +
		"CREATE TABLE quests (\n" +
		"    id TEXT PRIMARY KEY\n" +
		")` // weft:allow-table-ownership KB: selftest fixture\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("allow-token must suppress an offender in a multi-line literal, got %+v", violations)
	}
}

// TestFiresOnWhitespaceSeparatedKeywords is the bypass regression: valid DDL
// that separates CREATE and TABLE with a newline (or multiple spaces / a tab)
// must still be detected. A substring precheck for the exact "CREATE TABLE"
// phrase would skip the literal and let a foreign table bypass the guard.
func TestFiresOnWhitespaceSeparatedKeywords(t *testing.T) {
	for name, ddl := range map[string]string{
		"newline":     "CREATE\nTABLE quests (id TEXT PRIMARY KEY)",
		"doublespace": "CREATE  TABLE quests (id TEXT PRIMARY KEY)",
		"tab":         "CREATE\tTABLE quests (id TEXT PRIMARY KEY)",
	} {
		t.Run(name, func(t *testing.T) {
			files := baseline()
			files["plugins/weft-local/internal/storage/sqlite/offender.go"] =
				"package sqlite\n\nvar off = `" + ddl + "`\n"

			violations, _ := scanFixture(t, files)
			if len(violations) != 1 || violations[0].name != "quests" {
				t.Fatalf("whitespace-separated CREATE TABLE (%s) must fire naming %q, got %+v", name, "quests", violations)
			}
		})
	}
}

// TestVacuousContextFailsLoud: a configured context whose directory yields no
// CREATE TABLE literal is reported as vacuous (the fail-loud condition).
func TestVacuousContextFailsLoud(t *testing.T) {
	files := map[string]string{
		// quest + daemon populated, SDLC dir present but declares nothing.
		"internal/quest/schema.go":                            cleanQuestSrc,
		"internal/daemon/escalation/store.go":                 cleanDaemonSrc,
		"plugins/weft-local/internal/storage/sqlite/empty.go": "package sqlite\n\nvar notSchema = 0\n",
	}
	_, vacuous := scanFixture(t, files)
	if len(vacuous) != 1 || vacuous[0] != "plugins/weft-local/internal/storage/sqlite" {
		t.Fatalf("want the SDLC context flagged vacuous, got %v", vacuous)
	}
}

// TestMultipleTablesInOneLiteral: the fresh-schema pattern packs many CREATE
// TABLE statements into a single raw string; every one must be extracted and a
// single offender among them still fires.
func TestMultipleTablesInOneLiteral(t *testing.T) {
	files := baseline()
	files["internal/quest/schema.go"] = "package quest\n\nvar schema = `\n" +
		"CREATE TABLE IF NOT EXISTS _quest_meta (key TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS quests (id TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS strands (id TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS quest_journal (id TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS escalations (id TEXT);\n`\n" // <- daemon table smuggled into quest context

	violations, _ := scanFixture(t, files)
	if len(violations) != 1 || violations[0].name != "escalations" {
		t.Fatalf("want exactly one violation naming %q, got %+v", "escalations", violations)
	}
}

// TestRealAllowlistsAreDisjoint asserts the PRODUCTION contexts' allowed sets
// are pairwise disjoint: no table is allowed in two contexts. This closes the
// "silence the guard by adding the offending table to a second allowlist"
// evasion (e.g. adding `quests` to the SDLC set to mute the guard would make
// it non-disjoint with the quest set and fail here).
func TestRealAllowlistsAreDisjoint(t *testing.T) {
	seen := make(map[string]string)
	for _, spec := range contexts {
		for name := range spec.allowed {
			if other, dup := seen[name]; dup {
				t.Errorf("table %q allowed in TWO contexts: %s and %s — allowed sets must be disjoint", name, other, spec.dir)
			}
			seen[name] = spec.dir
		}
	}
}

// TestRealTreePasses is the committed-tree guardrail: scanning the ACTUAL repo
// dirs must yield zero violations and no vacuous context, so `go test` alone
// proves the real tree is clean (not just the synthetic fixtures).
func TestRealTreePasses(t *testing.T) {
	root := repoRoot(t)
	var violations []tableDecl
	for _, spec := range contexts {
		found, v, err := scanContext(root, spec)
		if err != nil {
			t.Fatalf("scanContext(%s): %v", spec.dir, err)
		}
		if len(found) == 0 {
			t.Errorf("real context %s yielded no CREATE TABLE literals (vacuous — schema moved?)", spec.dir)
		}
		violations = append(violations, v...)
	}
	if len(violations) != 0 {
		t.Fatalf("real tree must be clean, got %d violation(s): %+v", len(violations), violations)
	}
}

// repoRoot returns the repository root by walking up from the test's working
// directory (tools/lint-table-ownership) until it finds go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repo root (no go.mod found walking up)")
		}
		dir = parent
	}
}

func TestDispatchAdmissionOwnershipRejectsForeignTable(t *testing.T) {
	var spec contextSpec
	for _, candidate := range contexts {
		if candidate.dir == "internal/daemon/dispatch/admissionstore" {
			spec = candidate
		}
	}
	if spec.dir == "" {
		t.Fatal("admission journal missing from ownership inventory")
	}
	root := t.TempDir()
	dir := filepath.Join(root, spec.dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := []byte("package admissionstore\nconst schema = `CREATE TABLE dispatch_admissions (id TEXT); CREATE TABLE quests (id TEXT);`\n")
	if err := os.WriteFile(filepath.Join(dir, "schema.go"), source, 0600); err != nil {
		t.Fatal(err)
	}
	found, violations, err := scanContext(root, spec)
	if err != nil || len(found) != 2 || len(violations) != 1 {
		t.Fatalf("ownership mutation found=%v violations=%v err=%v", found, violations, err)
	}
}

func TestAdhocAuthorityOwnershipRejectsForeignTable(t *testing.T) {
	var spec contextSpec
	for _, candidate := range contexts {
		if candidate.dir == "internal/daemon/adhoclease" {
			spec = candidate
		}
	}
	want := set("adhoc_run_epochs", "adhoc_grants", "adhoc_task_bindings", "adhoc_operations", "adhoc_execution_drains", "adhoc_continuity", "adhoc_issuer_epochs", "adhoc_grant_epochs", "adhoc_binding_epochs", "adhoc_issued_references")
	if !maps.Equal(spec.allowed, want) {
		t.Fatalf("authority ownership differs from its exact host-owned schema: got %v want %v", spec.allowed, want)
	}
	root := t.TempDir()
	dir := filepath.Join(root, spec.dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := []byte("package adhoclease\nconst schema = `CREATE TABLE adhoc_grants (id TEXT); CREATE TABLE tasks (id TEXT);`\n")
	if err := os.WriteFile(filepath.Join(dir, "schema.go"), source, 0600); err != nil {
		t.Fatal(err)
	}
	found, violations, err := scanContext(root, spec)
	if err != nil || len(found) != 2 || len(violations) != 1 {
		t.Fatalf("ownership found=%v violations=%v err=%v", found, violations, err)
	}
}

func TestControllerSchemaOwnership(t *testing.T) {
	for _, spec := range contexts {
		if spec.dir == "internal/daemon/controllerstore" {
			_, meta := spec.allowed["_controller_meta"]
			_, admissions := spec.allowed["controller_admissions"]
			if spec.owner != "core" || spec.db != "daemon.db" || !meta || !admissions {
				t.Fatal(spec)
			}
			return
		}
	}
	t.Fatal("controller schema is not registered")
}

func TestRunStateSchemaOwnership(t *testing.T) {
	for _, spec := range contexts {
		if spec.dir == "internal/daemon/runstate" {
			if spec.owner != "core" || spec.db != "daemon.db" || len(spec.allowed) != 2 {
				t.Fatal(spec)
			}
			for _, name := range []string{"run_states", "_run_state_meta"} {
				if _, ok := spec.allowed[name]; !ok {
					t.Fatal(name)
				}
			}
			return
		}
	}
	t.Fatal("run-state schema is not registered")
}

func TestOutsideDecisionSchemaOwnership(t *testing.T) {
	for _, spec := range contexts {
		if spec.dir == "internal/daemon/outcomefacts" {
			if spec.owner != "core" || spec.db != "daemon.db" || len(spec.allowed) != 2 {
				t.Fatal(spec)
			}
			for _, name := range []string{"outside_decision_candidates", "outside_decision_facts"} {
				if _, ok := spec.allowed[name]; !ok {
					t.Fatal(name)
				}
			}
			return
		}
	}
	t.Fatal("neutral outcome schema is not registered")
}

func TestPoolStoreOwnershipExactSet(t *testing.T) {
	want := set("_pool_meta", "pool_runs", "pool_grants", "pool_operations", "pool_workers",
		"pool_process_holds", "pool_process_launches", "pool_process_recovery_operations",
		"pool_external_effect_pre_entry_decisions", "pool_fleet_enrollments")
	found := 0
	for _, spec := range contexts {
		if spec.dir != "internal/daemon/poolstore" {
			continue
		}
		found++
		if spec.owner != "core" || spec.db != "daemon.db" || !maps.Equal(spec.allowed, want) {
			t.Errorf("pool store ownership = %+v, want core daemon.db with exactly %v", spec, want)
		}
	}
	if found != 1 {
		t.Fatalf("pool store ownership contexts = %d, want 1", found)
	}
}

func TestAllowsPlacementTerminalObservationsInAdmissionStore(t *testing.T) {
	const dir = "internal/daemon/dispatch/admissionstore"
	root := writeTree(t, map[string]string{dir + "/schema.go": "package admissionstore\nconst schema = `CREATE TABLE dispatch_placement_terminal_observations (run_id TEXT PRIMARY KEY);`"})
	for _, spec := range contexts {
		if spec.dir == dir {
			found, violations, err := scanContext(root, spec)
			if err != nil || len(found) != 1 || len(violations) != 0 {
				t.Fatalf("observation table ownership: found=%v violations=%v err=%v", found, violations, err)
			}
			return
		}
	}
	t.Fatal("admissionstore ownership context missing")
}
