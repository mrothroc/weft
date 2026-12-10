package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Services-track EXIT GATE; later strengthened.
//
// The 3110 hard-fail import walk (cli_report.go hardFailNoExemptionDirs)
// structurally forbids ANY plugins/weft-local import in the already-drained
// host packages (internal/app, internal/service, internal/mcp, …). This exit
// gate is the complementary, allowlist-level lock for the services-track
// boundary: it asserts that the PRODUCTION subset of those packages carries
// ZERO KEEP-PERMANENT-COMPOSITION plugin exemptions.
//
// Why an allowlist-level gate and not another import scan: for the packages
// that are NOT in the hard-fail set (internal/cli, internal/pluginruntime) the
// policy question is "does a COMPOSITION-class composition-root exemption still
// exist?" — a property of the per-package allowlist entries (their permClass),
// not of the raw import graph. Reusing the existing parseAllowlistFile parser
// and permClass taxonomy keeps a single source of truth instead of a parallel
// classifier.
//
// Class policy (tightened in a later pass):
//   - COMPOSITION  → FORBIDDEN on the production subset. The services-track
//     literal-zero means no composition-root plugin wiring remains.
//   - TEST-FIXTURE → PERMITTED (permanent by design); shared service test
//     fixtures may author canonical plugin DTOs.
//
// SYNC-COMPOSITION is GONE: an earlier change retired the dev-test sync entirely (`weft sync`,
// the in-process syncengine, the neutral internal/sync contract, the MCP `sync`
// tool — replaced by the plugin-owned `weft export`/`weft import`). The class
// was abolished from the permClass taxonomy (allowlist.go validPermClasses), so
// a `KEEP-PERMANENT-SYNC-COMPOSITION` tag is now a hard parse error — strictly
// stronger than the prior "permitted" state. internal/sync no longer exists and
// is no longer an exit-gate package.
//
// Entries on *_test.go files are exempt entirely: test code may import plugin
// packages for parity fixtures (matching the forbiddenImportRules convention).

// exitGatePackages is the services-track boundary the exit gate locks.
// internal/app, internal/service, internal/mcp are also in the 3110 hard-fail
// set (any plugin import fails outright); the exit gate additionally covers
// internal/pluginruntime and internal/cli, where the sanctioned TEST-FIXTURE
// class is permitted but COMPOSITION is not. (internal/sync was removed when
// the dev-test sync was retired and the package deleted.)
var exitGatePackages = []string{
	"internal/app",
	"internal/cli",
	"internal/mcp",
	"internal/pluginruntime",
	"internal/service",
}

// exitGateForbiddenClass is the permClass forbidden on the production subset of
// the exit-gate packages. TEST-FIXTURE is the only sanctioned permitted class
// (SYNC-COMPOSITION was abolished in a prior refactor).
const exitGateForbiddenClass = "COMPOSITION"

// exitGateViolation is one production-subset COMPOSITION allowlist entry that
// the exit gate rejects.
type exitGateViolation struct {
	allowlistFile string // repo-relative allowlist .txt path
	srcLine       int    // 1-based line in the allowlist file
	importFile    string // repo-relative Go file the entry exempts
	importLine    int    // 1-based line of the import in that Go file
	importPath    string // the plugin import path
	permClass     string // always COMPOSITION here
}

func (v exitGateViolation) String() string {
	return fmt.Sprintf(
		"%s:%d: forbidden KEEP-PERMANENT-%s exemption for %s:%d (%s) — the services-track exit gate forbids COMPOSITION-class plugin exemptions on the production subset of %s; drain the import or, if it is genuinely a sanctioned shared-test-fixture exception, reclassify it as TEST-FIXTURE",
		v.allowlistFile, v.srcLine, v.permClass, v.importFile, v.importLine, v.importPath, strings.Join(exitGatePackages, ", "),
	)
}

// exitGateAllowlistFor returns the repo-relative allowlist file path for an
// exit-gate package directory (e.g. "internal/cli" →
// "tools/lint-core-purity/testdata/allowlist-internal-cli.txt").
func exitGateAllowlistFor(pkg string) string {
	// pkg is "internal/<name>"; the allowlist file is named by <name>.
	name := strings.TrimPrefix(pkg, "internal/")
	return filepath.ToSlash(filepath.Join(
		"tools", "lint-core-purity", "testdata",
		fmt.Sprintf("allowlist-internal-%s.txt", name),
	))
}

// runExitGate inspects the per-package allowlist files for the exit-gate
// packages and returns any production-subset COMPOSITION-class violations.
// A missing allowlist file contributes zero entries (not an error). repoRoot
// must be the directory containing go.mod so the allowlist files resolve.
func runExitGate(repoRoot string) ([]exitGateViolation, error) {
	var violations []exitGateViolation
	for _, pkg := range exitGatePackages {
		rel := exitGateAllowlistFor(pkg)
		abs := filepath.Join(repoRoot, filepath.FromSlash(rel))
		// A missing allowlist file contributes zero entries (mirrors
		// allowlistIndex.addFromFile). The gate still fails closed on any
		// COMPOSITION entry that IS present.
		if _, statErr := os.Stat(abs); os.IsNotExist(statErr) {
			continue
		}
		entries, err := parseAllowlistFile(abs)
		if err != nil {
			return nil, fmt.Errorf("exit gate: load %s: %w", rel, err)
		}
		for _, e := range entries {
			// Production subset only: test files may import plugins.
			if strings.HasSuffix(e.file, "_test.go") {
				continue
			}
			if e.permClass != exitGateForbiddenClass {
				continue
			}
			violations = append(violations, exitGateViolation{
				allowlistFile: rel,
				srcLine:       e.srcLine,
				importFile:    e.file,
				importLine:    e.line,
				importPath:    e.importPath,
				permClass:     e.permClass,
			})
		}
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].allowlistFile != violations[j].allowlistFile {
			return violations[i].allowlistFile < violations[j].allowlistFile
		}
		return violations[i].srcLine < violations[j].srcLine
	})
	return violations, nil
}
