package app

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
)

// TestCoreBootWithoutStorageProviderFails validates the startup guard
// introduced for bundled storage providers: disabling the only bundled storage provider must fail boot instead
// of constructing a partial app with storage operations failing later.
func TestCoreBootWithoutStorageProviderFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "core_boot_test.db")

	// Disable every plugin that the host environment (project + user dirs)
	// might supply, so this test is deterministic across developer machines
	// and CI. weft-local is the embedded plugin under test; hermeticDiskPlugins
	// covers the user-installed storage/review plugins (example-cloud,
	// example-review) a developer or CI runner might have. Under
	// the precedence-only contract an installed cloud plugin would otherwise
	// win storage and mask this no-storage guard. Any plugin name not on disk
	// is ignored automatically.
	disabled := append([]string{"weft-local"}, hermeticDiskPlugins...)

	cfg := &config.ResolvedConfig{
		Config: &config.Config{
			Process:         "simple-pipeline",
			PluginsDisabled: disabled,
		},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}

	_, err := New(dbPath, tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		if !strings.Contains(err.Error(), "no storage backend available") {
			t.Fatalf("New() error = %v; want no-storage guard", err)
		}
		return
	}
	t.Fatal("New() succeeded without an active storage provider")
}

// TestInternalMCPContainsOnlyPlatformToolSources is the structural litmus test
// for core/tool extraction: domain MCP tool source files must not live in
// internal/mcp after the SDLC plugin split.
func TestInternalMCPContainsOnlyPlatformToolSources(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	mcpDir := filepath.Join(repoRoot, "internal", "mcp")

	entries, err := os.ReadDir(mcpDir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", mcpDir, err)
	}

	forbidden := map[string]struct{}{
		"projects.go":  {},
		"tasks.go":     {},
		"releases.go":  {},
		"epics.go":     {},
		"journeys.go":  {},
		"designs.go":   {},
		"code.go":      {},
		"knowledge.go": {},
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if _, blocked := forbidden[entry.Name()]; blocked {
			t.Errorf("domain MCP tool source should not exist in core: %s", filepath.Join("internal", "mcp", entry.Name()))
		}
	}
}

// TestCorePackagesDoNotImportSDLCPlugin is a structural lint test that scans
// Go source files in core packages and verifies they do not import SDLC plugin
// packages. This prevents accidental coupling from core back to SDLC.
//
// Strict packages (must not import SDLC): internal/model, internal/storage,
// internal/mcp, internal/process, internal/config, internal/capability,
// internal/daemon, internal/executor.
// Forbidden imports: any plugin implementation package.
func TestCorePackagesDoNotImportSDLCPlugin(t *testing.T) {
	// Determine the repo root from the test file location.
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))

	// Strict: these packages must never import SDLC plugin packages.
	strictPackages := []string{
		"internal/model",
		"internal/storage",
		"internal/mcp",
		"internal/process",
		"internal/config",
		"internal/capability",
		"internal/daemon",
		"internal/executor",
	}

	warnPackages := []string{}

	forbiddenImports := []string{
		"plugins/weft-local/",
	}

	scanPackages := func(packages []string, strict bool) {
		for _, pkg := range packages {
			pkgDir := filepath.Join(repoRoot, pkg)
			entries, err := os.ReadDir(pkgDir)
			if err != nil {
				t.Logf("skipping %s: %v", pkg, err)
				continue
			}

			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
					continue
				}
				// Skip test files — they may legitimately reference SDLC for comparison.
				if strings.HasSuffix(entry.Name(), "_test.go") {
					continue
				}

				filePath := filepath.Join(pkgDir, entry.Name())
				violations := findForbiddenImports(filePath, forbiddenImports)
				for _, v := range violations {
					msg := "core package %s imports SDLC package:\n  file: %s (line %d)\n  import: %s"
					relPath, _ := filepath.Rel(repoRoot, filePath)
					if relPath == "" {
						relPath = filePath
					}
					if strict {
						t.Errorf(msg, pkg, relPath, v.line, v.importLine)
					} else {
						t.Logf("WARNING (known intermediate): "+msg, pkg, relPath, v.line, v.importLine)
					}
				}
			}
		}
	}

	scanPackages(strictPackages, true)
	scanPackages(warnPackages, false)
}

type importViolation struct {
	line       int
	importLine string
}

// findForbiddenImports scans a Go source file for forbidden import paths
// and returns any violations found.
func findForbiddenImports(filePath string, forbidden []string) []importViolation {
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer f.Close()

	var violations []importViolation
	scanner := bufio.NewScanner(f)
	inImportBlock := false
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		// Track import block boundaries.
		if strings.HasPrefix(line, "import (") {
			inImportBlock = true
			continue
		}
		if inImportBlock && line == ")" {
			inImportBlock = false
			continue
		}

		// Check single-line imports too.
		isImportLine := inImportBlock || strings.HasPrefix(line, "import ")

		if isImportLine {
			for _, fb := range forbidden {
				if strings.Contains(line, fb) {
					violations = append(violations, importViolation{
						line:       lineNum,
						importLine: strings.TrimSpace(line),
					})
				}
			}
		}

		// Stop scanning after imports are done (optimization).
		if !inImportBlock && lineNum > 1 && !strings.HasPrefix(line, "import") &&
			!strings.HasPrefix(line, "package") && !strings.HasPrefix(line, "//") &&
			line != "" && !strings.HasPrefix(line, "\"") {
			break
		}
	}

	return violations
}

func TestCorePersistentBootWithoutStorageProvider(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	cfg := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: append([]string{"weft-local"}, hermeticDiskPlugins...)}, Scope: config.ScopeProject, ProjectRoot: root}
	application, err := NewWithContext(WithCanonicalStorePolicy(context.Background(), true), filepath.Join(root, "sdlc.db"), root, cfg, nil, "", "", capability.New(), true, false, false)
	if err != nil {
		t.Fatalf("core persistent host required plugin storage: %v", err)
	}
	defer func() { _ = application.Close() }()
	// The storage ingress used by domain tools must refuse a missing component,
	// including SDLC reads, instead of returning an empty list or dereferencing nil.
	_, callErr := storageclient.New(application.componentRouter).Send(t.Context(), "list", plugin.EntityRequest{Entity: "tasks"})
	var refusal *plugin.ProtocolError
	if !errors.As(callErr, &refusal) || refusal.Code != "CAPABILITY_UNAVAILABLE" || refusal.Details["missing_capability"] != "storage" {
		t.Fatalf("storage-less task call: %v", callErr)
	}
	if application.DaemonTool() == nil {
		t.Fatal("core daemon missing without storage provider")
	}
}
