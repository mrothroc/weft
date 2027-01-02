// Command lint-table-ownership fails when a store's schema source declares a
// CREATE TABLE for a table that belongs to a DIFFERENT bounded context.
//
// # Why this guard exists
//
// Release "Storage bounded contexts" partitions local SQLite storage one DB
// per bounded context (quest.db, daemon.db, sdlc.db). The original defect —
// quest tables welded into weft-local's monolithic SDLC store — had NO gate:
// the core-purity lint (tools/lint-core-purity) checks Go IMPORTS, not what
// SCHEMA a store materializes. A store could silently define a CREATE TABLE
// for a foreign context's table (e.g. a `quests` table declared inside the
// SDLC schema) and nothing caught it. This guard closes that gate class: it
// maps each bounded-context schema-source directory to its allowed table set
// and fails if a schema source declares a table outside its context.
//
// What this guard checks
//
//  1. For each configured context (a schema-source directory + its allowed
//     table set): every non-test .go file is parsed with go/parser and the
//     value of every string / raw-string literal is scanned for
//     `CREATE TABLE [IF NOT EXISTS] <name>`. Scanning literal VALUES (not raw
//     file bytes) means comments, doc-string mentions, and
//     identifier-concatenated names are excluded by construction.
//  2. A discovered table name that is NOT in the directory's allowed set and
//     is NOT a transient rebuild temp table (`_<name>_rebuild`) is a
//     VIOLATION.
//  3. Per-directory anti-vacuous check: a configured directory that yields
//     ZERO CREATE TABLE literals fails LOUD (exit 2) — the schema was moved to
//     a file the config does not cover, or the directory was renamed, and the
//     guard would otherwise silently pass finding nothing to check.
//
// What this guard does NOT check
//
//   - Dynamic `CREATE TABLE IF NOT EXISTS %s` (the generic entity-vertical
//     mechanism in entity_store.go) and identifier-concatenated table names
//     (the `_weft_plugin_..._migrations` ledger in migrations/runner.go): no
//     literal table name exists, so a literal scan cannot see them. These are
//     name-parameterized generic mechanisms, not per-context owned schema.
//     The sibling RUNTIME guard (per-store sqlite_master allowlist assertions)
//     observes the actually-created table for defense-in-depth.
//   - _test.go files, the sqlitetest test-support package, vendor/,
//     node_modules/, hidden dirs, testdata/, and generated files
//     (*.gen.go, *_generated.go).
//   - FK `REFERENCES <other-context-table>(id)` clauses: the regex is anchored
//     on `CREATE TABLE`, so a cross-context foreign-key reference never fires.
//   - Lines carrying the escape token "weft:allow-table-ownership" (none exist
//     today — a foreign table in a schema source should be moved, not allowed).
//
// The disjointness of the allowed sets across contexts (no table allowed in
// two contexts, which would let an offender be silenced by editing an
// allowlist) is asserted by the self-test, not at run time.
//
// Self-tests: tools/lint-table-ownership/main_test.go (Makefile target
// lint-table-ownership-selftest), following the same convention as the other
// lint guards.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// allowToken suppresses a finding on the same source line. Use only for a
// genuinely load-bearing exception (none exist today — move the table to its
// owning context instead of allowing it here).
const allowToken = "weft:allow-table-ownership"

// createTableRe matches a CREATE TABLE statement inside an already-extracted
// string literal value and captures the table name. It is anchored on
// CREATE TABLE, so an FK `REFERENCES quests(id)` clause never matches. The
// optional leading quote char (" ` [) is consumed but not captured, so quoted
// identifiers are handled.
//
// The captured name is REQUIRED to be immediately followed by the column-list
// open paren (whitespace-tolerant): every real DDL statement is
// `CREATE TABLE <name> (col ...`. This trailing `\(` is what makes the match
// precise under RE2 (no lookahead):
//   - it prevents the optional `IF NOT EXISTS` group from being dropped and the
//     keyword `IF` captured as the name (IF is followed by NOT, not `(`);
//   - a dynamic `CREATE TABLE IF NOT EXISTS %s (` has `%s`, not an identifier,
//     between EXISTS and `(`, so it does not match — correctly invisible to
//     this literal scan.
var createTableRe = regexp.MustCompile("(?i)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\"`\\[]?([A-Za-z_][A-Za-z0-9_]*)[\"`\\]]?\\s*\\(")

// contextSpec is one bounded context: a schema-source directory (relative to
// the repo root), the store owner + on-disk DB it materializes (for
// diagnostics), and the set of table names that directory is allowed to
// declare.
type contextSpec struct {
	dir     string
	owner   string
	db      string
	allowed map[string]struct{}
}

// contexts is the authoritative store -> allowed-tables ownership map. Each
// context lists exactly the tables its schema source is permitted to CREATE.
// A table declared in a directory whose set does not contain it is a
// bounded-context violation. When a table is LEGITIMATELY added to a context,
// add its name to that context's set here (one reviewable line); the
// disjointness self-test guards against adding it to the wrong (or a second)
// context to silence the guard.
var contexts = []contextSpec{
	{dir: "internal/daemon/outcomefacts", owner: "core", db: "daemon.db", allowed: set("outside_decision_candidates", "outside_decision_facts")},
	{dir: "internal/daemon/runstate", owner: "core", db: "daemon.db", allowed: set("_run_state_meta", "run_states")},
	{dir: "internal/daemon/controllerstore", owner: "core", db: "daemon.db", allowed: set("_controller_meta", "controller_admissions")},
	{
		dir: "internal/daemon/poolstore", owner: "core", db: "daemon.db",
		allowed: set("_pool_meta", "pool_runs", "pool_grants", "pool_operations", "pool_workers",
			"pool_process_holds", "pool_process_launches", "pool_process_recovery_operations",
			"pool_external_effect_pre_entry_decisions", "pool_fleet_enrollments"),
	},
	{
		// Quest / focus-session store, core-owned. Greenfield quest.db.
		dir:   "internal/quest",
		owner: "core",
		db:    "quest.db",
		allowed: set(
			"_quest_meta",
			"quests",
			"strands",
			"quest_journal",
		),
	},
	{
		// Daemon / C2 escalation store, core-owned. Independent daemon.db,
		// the precedent this whole partitioning is modeled on.
		dir:   "internal/daemon/escalation",
		owner: "core",
		db:    "daemon.db",
		allowed: set(
			"escalation_owner_control", "escalation_owner_receipts",
			"_decision_inbox_meta", // Store-local schema/normalization gate.
			"decision_inbox",
		),
	},
	{
		dir:   "internal/daemon/dispatch/admissionstore",
		owner: "core", db: "daemon.db",
		allowed: set("dispatch_scheduler_capacity", "dispatch_admissions", "_dispatch_admission_meta", "dispatch_enqueue_submissions", "dispatch_enqueue_attempts", "dispatch_admission_session_fences", "dispatch_admission_recoveries", "dispatch_preparations", "dispatch_provider_handles", "dispatch_provider_evidence", "dispatch_placement_terminal_observations"),
	},
	{
		dir:   "internal/daemon/adhoclease",
		owner: "core", db: "daemon.db",
		allowed: set("adhoc_run_epochs", "adhoc_grants", "adhoc_task_bindings", "adhoc_operations", "adhoc_execution_drains", "adhoc_continuity", "adhoc_issuer_epochs", "adhoc_grant_epochs", "adhoc_binding_epochs", "adhoc_issued_references"),
	},
	{
		// SDLC-local store, weft-local plugin-owned. sdlc.db. Includes the
		// fresh-schema DDL (schema.go) plus migration-created real tables
		// (work_sessions family) under the migrations subtree. Must NOT
		// contain quest tables (the defect this release fixes) or daemon
		// tables.
		dir:   "plugins/weft-local/internal/storage/sqlite",
		owner: "weft-local plugin",
		db:    "sdlc.db",
		allowed: set(
			"_weft_meta",
			"interchange_imports",
			"workspaces",
			"workspace_assignments",
			"projects",
			"releases",
			"epics",
			"user_journeys",
			"tasks",
			"task_progress",
			"task_status_log",
			"task_queue",
			"tmpdir_recovery_discards",
			"external_effect_pre_entry_decisions",
			"worker_process_holds",
			"worker_process_launches",
			"worker_process_recovery_operations",
			"decision_migration_control", "decision_migration_records", "decision_migration_receipts",
			"task_completion_locks",
			"dispatch_session_reservations",
			"dispatch_lifecycle_handles",
			"dispatch_lifecycle_receipts",
			"dispatch_pool_adoptions",
			"dispatch_pool_receipts",
			"human_decision_requests",
			"release_review_attempts", "release_review_decisions",
			"run_continuations",
			"run_environment_problems",
			"worktree_clearance_holds",
			"adhoc_task_guards",
			"adhoc_effect_consumptions", "adhoc_task_incarnations", "adhoc_issuer_provenance",
			"adhoc_task_receipts",
			"agents",
			"work_logs",
			"designs",
			"task_dependencies",
			"release_dependencies",
			"release_code_review_deferrals",
			"review_results",
			"design_review_attestations",
			"design_operator_overrides",
			"design_approval_grandfathers",
			"cost_records",
			"gate_checkpoints",
			"decisions",
			"knowledge_relationships",
			"knowledge_history",
			"work_sessions",
			"work_session_primer_refs",
			"work_session_waivers",
			"worker_liveness",
			"pending_escalations",
			"decision_consumption_claims", "task_decisions", "task_decision_revisions", "decision_run_authorizations", "decision_selection_authorizations", "decision_publication_receipts", "decision_settlement_receipts",
		),
	},
}

func set(names ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		m[n] = struct{}{}
	}
	return m
}

// tableDecl is a CREATE TABLE declaration found in a schema source.
type tableDecl struct {
	file  string
	line  int
	name  string
	owner string
	db    string
	dir   string
}

// isTransientTemp reports whether name is a within-migration rebuild scaffold
// table (e.g. _tasks_v24_rebuild, _review_results_v35_rebuild). These are
// created and dropped inside a single migration transaction and are not owned
// schema, so they are not subject to the ownership check.
func isTransientTemp(name string) bool {
	return strings.HasPrefix(name, "_") && strings.HasSuffix(name, "_rebuild")
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	switch name {
	case "vendor", "node_modules", "testdata", "sqlitetest":
		// sqlitetest is a test-support package (non-_test.go bypass helpers);
		// its _tasks_force table is a test scaffold, not owned schema.
		return true
	}
	return false
}

func isGenerated(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// createTablesInFile parses path and returns every CREATE TABLE declaration
// found inside a string / raw-string literal. A declaration is suppressed when
// the allow token appears on its match line OR anywhere within the enclosing
// literal's line span (so the token works for multi-line raw-string schemas,
// whose suppressing comment necessarily follows the DDL text). Comments and
// identifier expressions are ignored because only *ast.BasicLit STRING values
// are scanned.
func createTablesInFile(fset *token.FileSet, path string) ([]tableDecl, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		// The build already guarantees the tree parses; skip a transient edge
		// file rather than failing the lint on it (mirrors the other guards).
		return nil, nil
	}

	allowLines := make(map[int]bool)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, allowToken) {
				start := fset.Position(c.Pos()).Line
				end := fset.Position(c.End()).Line
				for l := start; l <= end; l++ {
					allowLines[l] = true
				}
			}
		}
	}

	var out []tableDecl
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		// Run the authoritative regex on every string literal — no
		// stricter precheck. A precheck that looked for the exact "CREATE
		// TABLE" substring would MISS (and thus let bypass the guard) valid
		// DDL that separates the keywords with a newline/tab or multiple
		// spaces (e.g. `CREATE\nTABLE quests (...)`), which the
		// whitespace-tolerant regex accepts. The regex is the single source
		// of truth for what counts as a CREATE TABLE.
		matches := createTableRe.FindAllStringSubmatchIndex(val, -1)
		if len(matches) == 0 {
			return true
		}
		// The literal may hold multiple CREATE TABLE statements (the fresh
		// schema is one big raw string); capture every one, and attribute
		// each to the source line where its match text begins.
		base := fset.Position(lit.Pos()).Line
		// litAllowed is true when the allow token appears anywhere within
		// the line span of THIS literal. For a multi-line raw string the
		// suppressing comment necessarily sits on a line after the DDL text
		// (Go comments cannot live inside a raw string), so a strict
		// match-line-only check would never suppress a multi-line schema;
		// spanning the literal's lines fixes that while a single-line
		// literal + trailing comment still resolves on the shared line.
		litStart := base
		litEnd := fset.Position(lit.End()).Line
		litAllowed := false
		for l := litStart; l <= litEnd; l++ {
			if allowLines[l] {
				litAllowed = true
				break
			}
		}
		for _, m := range matches {
			name := val[m[2]:m[3]]
			line := base + strings.Count(val[:m[0]], "\n")
			if litAllowed || allowLines[line] {
				continue
			}
			out = append(out, tableDecl{file: path, line: line, name: name})
		}
		return true
	})
	return out, nil
}

// scanContext walks spec.dir under root and returns the OWNED (real, non-temp)
// tables it declares plus any ownership violations. A table not in spec.allowed
// and not a transient temp table is a violation; every declared name (temp
// tables excluded) counts toward the anti-vacuous coverage check via the
// returned found set.
func scanContext(root string, spec contextSpec) (found map[string]struct{}, violations []tableDecl, err error) {
	dirAbs := filepath.Join(root, spec.dir)
	fset := token.NewFileSet()
	found = make(map[string]struct{})
	walkErr := filepath.WalkDir(dirAbs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dirAbs && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || isGenerated(d.Name()) {
			return nil
		}
		decls, scanErr := createTablesInFile(fset, path)
		if scanErr != nil {
			return scanErr
		}
		for _, dcl := range decls {
			if isTransientTemp(dcl.name) {
				continue
			}
			found[dcl.name] = struct{}{}
			if _, ok := spec.allowed[dcl.name]; !ok {
				dcl.owner = spec.owner
				dcl.db = spec.db
				dcl.dir = spec.dir
				violations = append(violations, dcl)
			}
		}
		return nil
	})
	if walkErr != nil {
		return nil, nil, walkErr
	}
	return found, violations, nil
}

// scanAll runs every configured context under root. It returns the aggregated
// violations and, separately, the list of contexts that yielded ZERO owned
// tables (vacuous — a fail-loud condition the caller must surface).
func scanAll(root string) (violations []tableDecl, vacuous []string, err error) {
	for _, spec := range contexts {
		found, v, scanErr := scanContext(root, spec)
		if scanErr != nil {
			return nil, nil, fmt.Errorf("scanning context %s: %w", spec.dir, scanErr)
		}
		if len(found) == 0 {
			vacuous = append(vacuous, spec.dir)
		}
		violations = append(violations, v...)
	}
	return violations, vacuous, nil
}

func main() {
	// Always scan from the repo root "." (the Makefile invokes this with no
	// arguments); a fixed root keeps the path untainted for gosec's
	// path-traversal analysis, matching the other lint guards.
	violations, vacuous, err := scanAll(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-table-ownership:", err)
		os.Exit(2)
	}

	if len(vacuous) > 0 {
		sort.Strings(vacuous)
		fmt.Fprintf(os.Stderr, "lint-table-ownership: %d configured context(s) yielded no CREATE TABLE literals "+
			"(schema moved to an uncovered file, or the directory was renamed — the guard would be vacuous):\n", len(vacuous))
		for _, d := range vacuous {
			fmt.Fprintf(os.Stderr, "  %s\n", d)
		}
		fmt.Fprintln(os.Stderr, "\nUpdate the `contexts` map in tools/lint-table-ownership/main.go to point at the schema source.")
		os.Exit(2)
	}

	if len(violations) == 0 {
		fmt.Printf("lint-table-ownership: OK (%d bounded contexts; no store declares a table outside its context)\n", len(contexts))
		return
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		return violations[i].line < violations[j].line
	})
	fmt.Fprintf(os.Stderr, "lint-table-ownership: %d table(s) declared outside their bounded context:\n", len(violations))
	for _, v := range violations {
		fmt.Fprintf(os.Stderr, "  %s:%d  CREATE TABLE %q is not owned by context %s (%s / %s)\n",
			v.file, v.line, v.name, v.dir, v.owner, v.db)
	}
	fmt.Fprintf(os.Stderr, "\nMove the table's DDL to its owning context's schema source, or — if it genuinely belongs here — "+
		"add its name to that context's allowed set in tools/lint-table-ownership/main.go "+
		"(the disjointness self-test rejects allowing the same table in two contexts).\n")
	os.Exit(1)
}
