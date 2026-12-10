package service

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	taskLifecycleSQLStatement       = regexp.MustCompile("(?is)\\bUPDATE\\s+tasks\\s+SET\\b.*?(?:\\bWHERE\\b|[`\";])")
	taskLifecycleColumnAssignment   = regexp.MustCompile(`(?i)\b(status|claimed_by|claimed_at|completed_at)\s*=`)
	taskLifecycleUpdateConstruction = regexp.MustCompile(`\btaskLifecycleUpdate\s*\{`)
)

type lifecycleGuardFile struct {
	abs string
	rel string
}

func TestNoUnauthorizedTaskLifecycleSQLWrites(t *testing.T) {
	repoRoot := lifecycleGuardRepoRoot(t)
	sqliteRoot := filepath.Join(repoRoot, "plugins", "weft-local", "internal", "storage", "sqlite")
	allowedLifecycleSQLOwners := map[string]bool{
		// Runtime lifecycle writes must stay in tasks.go and be driven by
		// TaskService.Transition (the gate-enforced authority).
		"plugins/weft-local/internal/storage/sqlite/tasks.go": true,

		// Pre-migration repair SQL. This path runs from
		// schema.go::migrateTasksLifecycleConstraints BEFORE the lifecycle
		// CHECK constraints are applied and before the service layer (and
		// therefore TaskService.Transition) is available — it reverts
		// malformed pre-constraint rows (e.g. claimed/in_progress with an
		// empty claimed_by) back to a safe state so the constraints can be
		// added. It is a distinct, structurally-necessary lifecycle-write
		// owner, not an ad-hoc runtime path. The narrower repair-SQL safety
		// contract (only reverts to status='todo' / clears claims / backfills
		// completed_at) is asserted by the repair-SQL tests in the sqlite
		// package's lifecycle_validation_test.go.
		"plugins/weft-local/internal/storage/sqlite/schema_lifecycle_repair.go": true,
	}

	var files []lifecycleGuardFile
	var findings []string
	err := filepath.WalkDir(sqliteRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			// migrations: schema DDL, not runtime lifecycle writes.
			// sqlitetest: the plugin-internal, test-only bypass package
			// (raw SQL + forced-status planting). It is never reachable from a
			// production binary — it imports testing and is only pulled in by
			// test builds — so its deliberate constraint-bypassing writes are
			// the sanctioned test home, exactly as the former testing.go file
			// was exempted before the bypasses were moved into this package.
			if name == "migrations" || name == "migration" || name == "sqlitetest" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		files = append(files, lifecycleGuardFile{abs: path, rel: rel})
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", sqliteRoot, err)
	}
	for _, file := range files {
		contentBytes, err := os.ReadFile(file.abs)
		if err != nil {
			t.Fatalf("reading %s: %v", file.rel, err)
		}
		content := string(contentBytes)
		for _, loc := range taskLifecycleSQLStatement.FindAllStringIndex(content, -1) {
			statement := content[loc[0]:loc[1]]
			columns := lifecycleColumns(statement)
			if len(columns) == 0 || allowedLifecycleSQLOwners[file.rel] {
				continue
			}
			findings = append(findings, file.rel+":"+lineNumber(content, loc[0])+" writes "+strings.Join(columns, ", "))
		}
	}

	if len(findings) > 0 {
		sort.Strings(findings)
		t.Fatalf("unauthorized task lifecycle SQL writers found:\n%s", strings.Join(findings, "\n"))
	}
}

func TestNoUnauthorizedTaskLifecycleUpdateConstruction(t *testing.T) {
	repoRoot := lifecycleGuardRepoRoot(t)
	pluginRoot := filepath.Join(repoRoot, "plugins", "weft-local")
	allowedLifecycleUpdatePrefix := "plugins/weft-local/internal/service/"

	var files []lifecycleGuardFile
	var findings []string
	err := filepath.WalkDir(pluginRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "migrations" || name == "migration" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		files = append(files, lifecycleGuardFile{abs: path, rel: rel})
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", pluginRoot, err)
	}
	for _, file := range files {
		contentBytes, err := os.ReadFile(file.abs)
		if err != nil {
			t.Fatalf("reading %s: %v", file.rel, err)
		}
		content := string(contentBytes)
		for _, loc := range taskLifecycleUpdateConstruction.FindAllStringIndex(content, -1) {
			if strings.HasPrefix(file.rel, allowedLifecycleUpdatePrefix) {
				continue
			}
			findings = append(findings, file.rel+":"+lineNumber(content, loc[0]))
		}
	}

	if len(findings) > 0 {
		sort.Strings(findings)
		t.Fatalf("unauthorized taskLifecycleUpdate constructors found:\n%s", strings.Join(findings, "\n"))
	}
}

func lifecycleGuardRepoRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locating test file")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(repoRoot, "go.work")); err != nil {
		t.Fatalf("computed repo root %s missing go.work: %v", repoRoot, err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "Makefile")); err != nil {
		t.Fatalf("computed repo root %s missing Makefile: %v", repoRoot, err)
	}
	return repoRoot
}

func lifecycleColumns(statement string) []string {
	matches := taskLifecycleColumnAssignment.FindAllStringSubmatch(statement, -1)
	columns := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, match := range matches {
		column := strings.ToLower(match[1])
		if seen[column] {
			continue
		}
		seen[column] = true
		columns = append(columns, column)
	}
	return columns
}

func lineNumber(content string, offset int) string {
	line := 1
	for _, ch := range content[:offset] {
		if ch == '\n' {
			line++
		}
	}
	return strconv.Itoa(line)
}
