package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTempFile writes contents to a temp dir as <name>.go and returns the dir.
func writeTempFile(t *testing.T, name, contents string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	return dir
}

func TestWalker_NoForbiddenPatterns_Passes(t *testing.T) {
	src := `package fixture

type Neutral struct {
	ID   string
	Name string
}
`
	dir := writeTempFile(t, "neutral.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenFieldName_Fails(t *testing.T) {
	for _, name := range []string{
		"OutOfScopeConcerns",
		"InScopeSummary",
		"ActionClass",
		"RequestEscalation",
	} {
		t.Run(name, func(t *testing.T) {
			src := `package fixture

type Bad struct {
	` + name + ` string
}
`
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for %s, got %d: %+v", name, len(got), got)
			}
			if got[0].name != name {
				t.Errorf("violation name = %q, want %q", got[0].name, name)
			}
			if got[0].kind != "forbidden-field" {
				t.Errorf("violation kind = %q, want forbidden-field", got[0].kind)
			}
		})
	}
}

func TestWalker_ForbiddenFieldName_WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

type LegacyBridge struct {
	OutOfScopeConcerns []string ` + "`json:\"out_of_scope_concerns\"`" + ` // purity-allow:legacy-migration-bridge
}
`
	dir := writeTempFile(t, "bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist marker, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenFieldName_AllowlistEmptyReason_Fails(t *testing.T) {
	src := `package fixture

type EmptyReason struct {
	OutOfScopeConcerns string // purity-allow:
}
`
	dir := writeTempFile(t, "empty.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for empty reason, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenLiteralValue_TopLevelConst_Fails(t *testing.T) {
	src := `package fixture

const ActionFix = "AUTO_FIX"
`
	dir := writeTempFile(t, "const.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for top-level const literal, got %d: %+v", len(got), got)
	}
	if got[0].name != "AUTO_FIX" {
		t.Errorf("violation name = %q, want AUTO_FIX", got[0].name)
	}
	if got[0].kind != "forbidden-literal" {
		t.Errorf("violation kind = %q, want forbidden-literal", got[0].kind)
	}
}

func TestWalker_ForbiddenLiteralValue_FunctionBody_Passes(t *testing.T) {
	src := `package fixture

func Classify(label string) string {
	switch label {
	case "AUTO_FIX":
		return "fix"
	case "HUMAN_DECISION":
		return "ask"
	}
	return "unknown"
}
`
	dir := writeTempFile(t, "fn.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations for function-body literals, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenLiteralValue_WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

const ActionFix = "AUTO_FIX" // purity-allow:transitional-export-deleted-in-v7
`
	dir := writeTempFile(t, "const.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_AllowlistDocCommentExemptsDocumentedLine(t *testing.T) {
	src := `package fixture

// purity-allow:transitional-export-deleted-in-v7
const ActionFix = "AUTO_FIX"
`
	dir := writeTempFile(t, "const.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with doc allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_AllowlistTrailingCommentDoesNotExemptNextLine(t *testing.T) {
	src := `package fixture

const ActionFix = "AUTO_FIX" // purity-allow:transitional-export-deleted-in-v7
const ActionAsk = "HUMAN_DECISION"
`
	dir := writeTempFile(t, "const.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation after trailing allowlist, got %d: %+v", len(got), got)
	}
	if got[0].name != "HUMAN_DECISION" {
		t.Errorf("violation name = %q, want HUMAN_DECISION", got[0].name)
	}
}

func TestWalker_UsageShape_Fails(t *testing.T) {
	src := `package fixture

type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CostUSD          float64
}

type Result struct {
	Usage *Usage
}
`
	dir := writeTempFile(t, "usage.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected at least 1 violation for Usage shape, got 0")
	}
	// The Usage type itself should trigger forbidden-usage-shape, AND
	// its fields trigger forbidden-field on PromptTokens etc.
	hasShape := false
	for _, v := range got {
		if v.kind == "forbidden-usage-shape" {
			hasShape = true
		}
	}
	if !hasShape {
		t.Errorf("expected forbidden-usage-shape violation, got: %+v", got)
	}
}

func TestWalker_UsageShape_WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

// Usage is a metering carrier.
//
// purity-allow:metering-shim-used-by-cloud-billing
type Usage struct {
	PromptTokens     int ` + "`json:\"prompt_tokens\"`" + ` // purity-allow:metering-shim
	CompletionTokens int ` + "`json:\"completion_tokens\"`" + ` // purity-allow:metering-shim
	CostUSD          float64 ` + "`json:\"cost_usd\"`" + ` // purity-allow:metering-shim
}
`
	dir := writeTempFile(t, "usage.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist on Usage, got %d: %+v", len(got), got)
	}
}

func TestWalker_TestFiles_ExcludedFromFieldCheck(t *testing.T) {
	src := `package fixture

type FakeFinding struct {
	ActionClass string
}
`
	dir := writeTempFile(t, "fake_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations in _test.go, got %d: %+v", len(got), got)
	}
}

func TestWalker_TestFiles_StillCheckedForLiterals(t *testing.T) {
	src := `package fixture

const TestActionFix = "AUTO_FIX"
`
	dir := writeTempFile(t, "const_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation in _test.go for top-level const, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenPluginImport_ProductionFile_Fails(t *testing.T) {
	src := `package fixture

import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for plugin import, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-plugin-import" {
		t.Errorf("violation kind = %q, want forbidden-plugin-import", got[0].kind)
	}
}

func TestWalker_ForbiddenPluginImport_WithCategoryAllow_Passes(t *testing.T) {
	src := `package fixture

// purity-allow:plugin-import:legacy-embedded-registration
import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with plugin import allow marker, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSDLCContractImport_Fails(t *testing.T) {
	src := `package fixture

import _ "wefthq.dev/weft/sdlc-contract"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for SDLC contract import, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-sdlc-contract-import" {
		t.Errorf("violation kind = %q, want forbidden-sdlc-contract-import", got[0].kind)
	}
}

func TestWalker_ForbiddenDomainImport_Fails(t *testing.T) {
	src := `package fixture

import _ "wefthq.dev/weft/internal/model"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for domain import, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-domain-import" {
		t.Errorf("violation kind = %q, want forbidden-domain-import", got[0].kind)
	}
}

func TestWalker_ForbiddenPluginImport_TestFileExcluded(t *testing.T) {
	src := `package fixture

import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	dir := writeTempFile(t, "imports_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 import violations in _test.go, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenDomainLiteral_TopLevelProductionConst_Fails(t *testing.T) {
	src := `package fixture

const DefaultProcessName = "software-engineering"
`
	dir := writeTempFile(t, "domain.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected violation for production SDLC process literal, got 0")
	}
	found := false
	for _, v := range got {
		if v.kind == "forbidden-literal" && v.name == "software-engineering" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected forbidden-literal for software-engineering, got %+v", got)
	}
}

func TestWalker_ForbiddenDomainLiteral_TestFileExcluded(t *testing.T) {
	src := `package fixture

const DefaultProcessName = "software-engineering"
`
	dir := writeTempFile(t, "domain_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 domain literal violations in _test.go, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenIdentifier_SDLCProcessOwner_Fails(t *testing.T) {
	src := `package fixture

func RegisterSDLCPreconditions() error { return nil }
`
	dir := writeTempFile(t, "domain.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for SDLC process owner identifier, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-identifier" {
		t.Errorf("violation kind = %q, want forbidden-identifier", got[0].kind)
	}
}

// --- per-line domain-import allowlist hardening ---
//
// These tests pin the contract that domain-import exemptions
// MUST come from the per-line pending allowlist files. The broad
// `// purity-allow:domain-import:...` package-level escape hatch is
// no longer honoured by lint-core-purity.

func TestWalker_ForbiddenDomainImport_FileLevelAllowNoLongerExempts(t *testing.T) {
	// A file-level purity-allow:domain-import marker MUST NOT exempt a
	// forbidden-domain-import. Reintroducing the broad escape hatch by
	// accident is the regression this test catches.
	src := `package fixture

// purity-allow:domain-import:legacy-broad-allow-should-be-ignored
import _ "wefthq.dev/weft/internal/model"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation despite file-level domain-import allow, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-domain-import" {
		t.Errorf("violation kind = %q, want forbidden-domain-import", got[0].kind)
	}
}

func TestWalker_ForbiddenDomainImport_NonDomainCategoryAllowStillHonoured(t *testing.T) {
	// Other rule categories (plugin-import, sdlc-contract-import,
	// deleted-internal-gate-import) keep file-level allow markers
	// because they describe categorical structural escapes rather than
	// per-call-site migration debt.
	src := `package fixture

// purity-allow:plugin-import:legacy-embedded-registration
import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	dir := writeTempFile(t, "imports.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with plugin-import allow, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenDomainImport_AllowlistEntryExempts(t *testing.T) {
	// Stage a synthetic internal/cli tree containing a forbidden-domain
	// import; build an allowlistIndex that exempts that exact tuple;
	// verify the lint sees zero violations.
	dir := t.TempDir()
	cliDir := filepath.Join(dir, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package cli

import _ "wefthq.dev/weft/internal/model"
`
	if err := os.WriteFile(filepath.Join(cliDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Without the allowlist, the lint hard-fails.
	got, err := lint(filepath.Join(dir, "internal", "cli"))
	if err != nil {
		t.Fatalf("lint without allowlist: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation without allowlist, got %d: %+v", len(got), got)
	}

	// With an allowlist entry for the exact tuple, the violation is exempted.
	idx := newAllowlistIndex()
	idx.keys["internal/cli/fixture.go:3:wefthq.dev/weft/internal/model"] = true
	got, err = lintWithAllowlist(filepath.Join(dir, "internal", "cli"), dir, idx)
	if err != nil {
		t.Fatalf("lint with allowlist: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist entry, got %d: %+v", len(got), got)
	}
}

func TestWalker_HardFailPackage_AllowlistEntryIgnored(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "internal", "app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package app

import _ "wefthq.dev/weft/plugins/weft-local/storage"
`
	if err := os.WriteFile(filepath.Join(appDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	idx := newAllowlistIndex()
	idx.keys["internal/app/fixture.go:3:wefthq.dev/weft/plugins/weft-local/storage"] = true

	got, err := lintWithAllowlist(filepath.Join(dir, "internal", "app"), dir, idx)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation despite exact allowlist entry, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-domain-import" {
		t.Errorf("violation kind = %q, want forbidden-domain-import", got[0].kind)
	}
	if got[0].allowlisted {
		t.Errorf("hard-fail violation was marked allowlisted")
	}
}

func TestWalker_ForbiddenDomainImport_AllowlistMissEntryStillFails(t *testing.T) {
	// A NEW domain import in internal/app that is NOT on the allowlist
	// must still hard-fail even when the index is populated for other
	// entries. This catches the regression where a developer adds a
	// fresh import without updating the allowlist.
	dir := t.TempDir()
	appDir := filepath.Join(dir, "internal", "app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package app

import (
	_ "wefthq.dev/weft/internal/model"
	_ "wefthq.dev/weft/plugins/weft-local/storage"
)
`
	if err := os.WriteFile(filepath.Join(appDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	idx := newAllowlistIndex()
	// In a hard-fail package, even the matching model allowlist entry is
	// ignored. Both the model import and the off-allowlist storage import
	// must fail.
	idx.keys["internal/app/fixture.go:4:wefthq.dev/weft/internal/model"] = true

	got, err := lintWithAllowlist(filepath.Join(dir, "internal", "app"), dir, idx)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 violations (hard-fail model + storage imports), got %d: %+v", len(got), got)
	}
	for _, v := range got {
		if v.kind != "forbidden-domain-import" {
			t.Errorf("violation kind = %q, want forbidden-domain-import", v.kind)
		}
		if v.allowlisted {
			t.Errorf("hard-fail violation was marked allowlisted: %+v", v)
		}
	}
	if !hasViolationNamed(got, "wefthq.dev/weft/internal/model") {
		t.Errorf("expected model violation, got %+v", got)
	}
	if !hasViolationNamed(got, "wefthq.dev/weft/plugins/weft-local/storage") {
		t.Errorf("expected storage violation, got %+v", got)
	}
}

func hasViolationNamed(violations []violation, name string) bool {
	for _, v := range violations {
		if v.name == name {
			return true
		}
	}
	return false
}

func TestWalker_AppMCPFilesHaveNoFileLevelDomainImportAllow(t *testing.T) {
	// Regression guard: no internal/app or internal/mcp file should
	// carry a `purity-allow:domain-import:...` package-level marker.
	// An earlier change removed all such markers and routed exemptions through
	// the per-line allowlist. Reintroducing the broad escape hatch
	// short-circuits the per-line tracking and should be caught here.
	root := repoRoot(t)
	for _, dir := range []string{"internal/app", "internal/mcp"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatalf("readdir %s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(root, dir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if strings.Contains(string(data), "purity-allow:domain-import") {
				t.Errorf("%s: file-level `purity-allow:domain-import:...` marker reintroduced; this escape hatch was retired — add a per-line entry to tools/lint-core-purity/testdata/allowlist-internal-%s.txt instead", path, filepath.Base(dir))
			}
		}
	}
}

// TestWalker_RealCore is the regression guard: lint the actual core/
// directory at the repo root and expect zero violations. If a future agent
// adds a forbidden pattern, this test fails before the change merges.
func TestWalker_RealCore(t *testing.T) {
	// Find the repo root by walking up from this test file.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatalf("could not find repo root from %s", wd)
		}
		root = parent
	}
	coreDir := filepath.Join(root, "core")
	got, err := lint(coreDir)
	if err != nil {
		t.Fatalf("lint real core: %v", err)
	}
	if len(got) != 0 {
		var b strings.Builder
		for _, v := range got {
			b.WriteString(v.String())
			b.WriteString("\n")
		}
		t.Fatalf("real core has %d purity violations; this test must always be 0:\n%s", len(got), b.String())
	}
}

func TestWalker_RealGenericHostPackages(t *testing.T) {
	root := repoRoot(t)
	// Load the per-line domain-import pending allowlists so this test
	// mirrors what `lint-core-purity` does at the CLI entrypoint
	// (allowlist-backed exemption for internal/app and internal/mcp
	// transitional debt, plus the hard-gate expansion allowlists).
	idx := newAllowlistIndex()
	for _, rel := range domainImportAllowlistDirs {
		if err := idx.addFromFile(filepath.Join(root, rel)); err != nil {
			t.Fatalf("load allowlist %s: %v", rel, err)
		}
	}
	for _, dir := range hardGateDirsForTest(t) {
		t.Run(dir, func(t *testing.T) {
			got, err := lintWithAllowlist(filepath.Join(root, dir), root, idx)
			if err != nil {
				t.Fatalf("lint real %s: %v", dir, err)
			}
			if len(got) != 0 {
				var b strings.Builder
				for _, v := range got {
					b.WriteString(v.String())
					b.WriteString("\n")
				}
				t.Fatalf("real %s has %d purity violations; this test must always be 0:\n%s", dir, len(got), b.String())
			}
		})
	}
}

// --- forbidden cloud-shape identifiers ---

func TestWalker_ForbiddenIdentifier_CloudGateRouterTypes_Fails(t *testing.T) {
	for _, name := range []string{
		"HydrationMode",
		"HydrationGateConfig",
		"codeReviewProjectData",
		"CodeReviewProjectData",
	} {
		t.Run(name, func(t *testing.T) {
			src := `package fixture

type ` + name + ` struct {
	Field string
}
`
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for %s, got %d: %+v", name, len(got), got)
			}
			if got[0].name != name {
				t.Errorf("violation name = %q, want %q", got[0].name, name)
			}
			if got[0].kind != "forbidden-identifier" {
				t.Errorf("violation kind = %q, want forbidden-identifier", got[0].kind)
			}
		})
	}
}

func TestWalker_ForbiddenIdentifier_CloudGateRouterFunctions_Fails(t *testing.T) {
	for _, name := range []string{
		"marshalArtifactForCloud",
		"codeInputToCloudPayload",
		"SelectHydrationMode",
		"DefaultHydrationGateConfig",
	} {
		t.Run(name, func(t *testing.T) {
			src := `package fixture

func ` + name + `(in string) string {
	return in
}
`
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for %s, got %d: %+v", name, len(got), got)
			}
			if got[0].name != name {
				t.Errorf("violation name = %q, want %q", got[0].name, name)
			}
			if got[0].kind != "forbidden-identifier" {
				t.Errorf("violation kind = %q, want forbidden-identifier", got[0].kind)
			}
		})
	}
}

func TestWalker_ForbiddenIdentifier_WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

type HydrationMode string // purity-allow:cloud-bridge:legacy-deferred

func marshalArtifactForCloud(in string) string { return in } // purity-allow:cloud-bridge:legacy-deferred
`
	dir := writeTempFile(t, "bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenIdentifier_TestFiles_ExcludedFromIdentifierCheck(t *testing.T) {
	src := `package fixture

type HydrationMode string

func marshalArtifactForCloud(in string) string { return in }
`
	dir := writeTempFile(t, "bridge_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations in _test.go for forbidden identifiers, got %d: %+v", len(got), got)
	}
}

// --- cloud-shape forbidden field names ---

func TestWalker_ForbiddenFieldName_CloudShape_Fails(t *testing.T) {
	for _, name := range []string{
		"ProjectData",
		"SubmittedFiles",
		"FileContent",
	} {
		t.Run(name, func(t *testing.T) {
			src := `package fixture

type Bad struct {
	` + name + ` string
}
`
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for %s, got %d: %+v", name, len(got), got)
			}
			if got[0].name != name {
				t.Errorf("violation name = %q, want %q", got[0].name, name)
			}
		})
	}
}

// --- cloud-shape forbidden top-level literals ---

func TestWalker_ForbiddenLiteralValue_CloudShape_TopLevelConst_Fails(t *testing.T) {
	for _, lit := range []string{"project_data", "submitted_files", "gate_hydration_mode"} {
		t.Run(lit, func(t *testing.T) {
			src := `package fixture

const Tag = "` + lit + `"
`
			dir := writeTempFile(t, "const.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			found := false
			for _, v := range got {
				if v.kind == "forbidden-literal" && v.name == lit {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected forbidden-literal for %s, got %+v", lit, got)
			}
		})
	}
}

func TestWalker_ForbiddenJSONTag_CloudShape_Fails(t *testing.T) {
	for _, tag := range []string{"project_data", "submitted_files", "file_content"} {
		t.Run(tag, func(t *testing.T) {
			src := "package fixture\n\ntype Payload struct {\n\tValue string `json:\"" + tag + ",omitempty\"`\n}\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for json tag %s, got %d: %+v", tag, len(got), got)
			}
			if got[0].kind != "forbidden-json-tag" {
				t.Errorf("violation kind = %q, want forbidden-json-tag", got[0].kind)
			}
		})
	}
}

func TestWalker_ForbiddenSemanticComment_CloudShape_Fails(t *testing.T) {
	src := `package fixture

// The provider expects project_data with submitted_files and file_content.
func BuildPayload() {}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected at least 1 violation for cloud-shape comment, got 0")
	}
	if got[0].kind != "forbidden-comment" {
		t.Errorf("violation kind = %q, want forbidden-comment", got[0].kind)
	}
}

func TestWalker_ForbiddenSemanticString_FunctionBody_Fails(t *testing.T) {
	src := `package fixture

func Entity() string {
	return "collaboration findings"
}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for semantic string, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-string" {
		t.Errorf("violation kind = %q, want forbidden-string", got[0].kind)
	}
}

func TestWalker_ForbiddenSemanticComment_IdentityProvider_Fails(t *testing.T) {
	src := `package fixture

// Firebase token handling belongs to an auth plugin.
func RefreshToken() {}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for provider-specific auth comment, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-comment" {
		t.Errorf("violation kind = %q, want forbidden-comment", got[0].kind)
	}
}

func TestWalker_ForbiddenSemanticTerms_TestFileExcluded(t *testing.T) {
	src := `package fixture

// Test fixture can use project_data vocabulary.
type Payload struct {
	Value string ` + "`json:\"project_data,omitempty\"`" + `
}

func Entity() string { return "collaboration findings" }
`
	dir := writeTempFile(t, "fixture_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations in _test.go, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_PluginOwnedAllowed(t *testing.T) {
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins", "example")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	src := `package example

// Plugin-owned payload can use project_data.
type Payload struct {
	Value string ` + "`json:\"project_data,omitempty\"`" + `
}
`
	if err := os.WriteFile(filepath.Join(pluginDir, "payload.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write plugin fixture: %v", err)
	}
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations in plugin-owned package, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

// project_data retained for transitional compatibility. purity-allow:cloud-protocol-fixture
type Payload struct {
	Value string ` + "`json:\"project_data,omitempty\"`" + ` // purity-allow:cloud-protocol-fixture
}

func Entity() string { return "collaboration findings" } // purity-allow:cloud-protocol-fixture
`
	dir := writeTempFile(t, "bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations with allowlist, got %d: %+v", len(got), got)
	}
}

// --- review-service/BFF progress and review-result vocabulary ---

func TestWalker_ForbiddenLiteralValue_V71SSEProgress_TopLevelConst_Fails(t *testing.T) {
	for _, lit := range []string{
		"review_progress",
		"review_started",
		"review_completed",
		"stage_progress",
		"provider_progress",
	} {
		t.Run(lit, func(t *testing.T) {
			src := `package fixture

const EventName = "` + lit + `"
`
			dir := writeTempFile(t, "const.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			found := false
			for _, v := range got {
				if v.kind == "forbidden-literal" && v.name == lit {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected forbidden-literal for %s, got %+v", lit, got)
			}
		})
	}
}

func TestWalker_ForbiddenJSONTag_SSEProgress_Fails(t *testing.T) {
	for _, tag := range []string{
		"review_progress",
		"review_started",
		"review_completed",
		"stage_progress",
		"stage_output",
		"provider_progress",
		"provider_metrics",
	} {
		t.Run(tag, func(t *testing.T) {
			src := "package fixture\n\ntype Payload struct {\n\tValue string `json:\"" + tag + ",omitempty\"`\n}\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for json tag %s, got %d: %+v", tag, len(got), got)
			}
			if got[0].kind != "forbidden-json-tag" {
				t.Errorf("violation kind = %q, want forbidden-json-tag", got[0].kind)
			}
			if got[0].name != tag {
				t.Errorf("violation name = %q, want %q", got[0].name, tag)
			}
		})
	}
}

func TestWalker_ForbiddenJSONTag_ReviewResult_Fails(t *testing.T) {
	for _, tag := range []string{
		"corrected_finding",
		"original_finding",
		"finding_hash",
		"finding_category",
		"finding_severity",
		"finding_summary",
		"finding_type",
		"review_output",
		"review_summary",
		"review_checklist",
		"overall_assessment",
		"plan_quality_assessment",
		"manual_review_required",
		"bypassed_tools",
		"why_not_a_finding",
	} {
		t.Run(tag, func(t *testing.T) {
			src := "package fixture\n\ntype Payload struct {\n\tValue string `json:\"" + tag + ",omitempty\"`\n}\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for json tag %s, got %d: %+v", tag, len(got), got)
			}
			if got[0].kind != "forbidden-json-tag" {
				t.Errorf("violation kind = %q, want forbidden-json-tag", got[0].kind)
			}
			if got[0].name != tag {
				t.Errorf("violation name = %q, want %q", got[0].name, tag)
			}
		})
	}
}

func TestWalker_ForbiddenSemanticTerm_V71SSEProgressComment_Fails(t *testing.T) {
	src := `package fixture

// review_progress is a provider-owned SSE event name.
func BuildPayload() {}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for semantic comment, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-comment" {
		t.Errorf("violation kind = %q, want forbidden-comment", got[0].kind)
	}
	if got[0].name != "review_progress" {
		t.Errorf("violation name = %q, want review_progress", got[0].name)
	}
}

func TestWalker_ForbiddenSemanticTerm_V71ReviewResultString_Fails(t *testing.T) {
	src := `package fixture

func DecisionFlag() string {
	return "manual_review_required"
}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation for semantic string, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-string" {
		t.Errorf("violation kind = %q, want forbidden-string", got[0].kind)
	}
	if got[0].name != "manual_review_required" {
		t.Errorf("violation name = %q, want manual_review_required", got[0].name)
	}
}

func TestWalker_ForbiddenSemanticTerms_V71NeutralBareTermsPass(t *testing.T) {
	src := `package fixture

// stage finding findings provider review summary assessment output checklist
func Neutral() string {
	return "stage finding provider review summary"
}
`
	dir := writeTempFile(t, "neutral.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations for neutral bare terms, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_V71CompoundRequiresBoundary(t *testing.T) {
	src := `package fixture

// review_progression is a longer adjacent word, not the provider-owned token.
func Neutral() string {
	return "xreview_progress review_progress_extra"
}
`
	dir := writeTempFile(t, "neutral.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations for adjacent compound text, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_V71PluginOwnedAllowed(t *testing.T) {
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins", "example")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	src := `package example

// Plugin-owned review result can require manual_review_required.
type Payload struct {
	Value string ` + "`json:\"review_output,omitempty\"`" + `
}

func Reason() string { return "why_not_a_finding" }
`
	if err := os.WriteFile(filepath.Join(pluginDir, "payload.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write plugin fixture: %v", err)
	}
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations in plugin-owned package, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_V71TestFileAllowed(t *testing.T) {
	src := `package fixture

// Test fixture can use provider_metrics vocabulary.
type Payload struct {
	Value string ` + "`json:\"review_summary,omitempty\"`" + `
}

func Fixture() string { return "finding_type" }
`
	dir := writeTempFile(t, "fixture_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations in _test.go, got %d: %+v", len(got), got)
	}
}

func TestWalker_ForbiddenSemanticTerms_V71WithAllowlist_Passes(t *testing.T) {
	src := `package fixture

// manual_review_required retained for transitional compatibility. purity-allow:cloud-protocol-fixture
type Payload struct {
	Value string ` + "`json:\"review_progress,omitempty\"`" + ` // purity-allow:cloud-protocol-fixture
}

func Entity() string { return "review_output" } // purity-allow:cloud-protocol-fixture
`
	dir := writeTempFile(t, "bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 semantic violations with allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_KnowledgeSurfaceGenericTermsPass(t *testing.T) {
	src := `package fixture

// embedding context packet relation source evidence context_window
type Packet struct {
	ContextWindow int ` + "`json:\"context_window,omitempty\"`" + `
	Source string ` + "`json:\"source,omitempty\"`" + `
	Evidence string ` + "`json:\"evidence,omitempty\"`" + `
}

func Summary() string {
	return "embedding relation source evidence context_window"
}
`
	dir := writeTempFile(t, "knowledge_packet.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations for generic knowledge terms, got %d: %+v", len(got), got)
	}
}

func TestWalker_KnowledgeSurfaceOntologyJSONTagsFail(t *testing.T) {
	for _, tag := range []string{
		"ticket_status",
		"sprint_id",
		"release_id",
		"task_id",
		"project_id",
		"review_verdict",
	} {
		t.Run(tag, func(t *testing.T) {
			src := "package fixture\n\ntype Payload struct {\n\tValue string `json:\"" + tag + ",omitempty\"`\n}\n"
			dir := writeTempFile(t, "knowledge_payload.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for knowledge ontology tag %s, got %d: %+v", tag, len(got), got)
			}
			if got[0].kind != "forbidden-knowledge-ontology-tag" {
				t.Errorf("violation kind = %q, want forbidden-knowledge-ontology-tag", got[0].kind)
			}
			if got[0].name != tag {
				t.Errorf("violation name = %q, want %q", got[0].name, tag)
			}
		})
	}
}

func TestWalker_KnowledgeSurfaceOntologySemanticTermsFail(t *testing.T) {
	src := `package fixture

// project_id is a plugin-owned ontology filter.
func Query() string {
	return "release_id"
}
`
	dir := writeTempFile(t, "knowledge_terms.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	kinds := map[string]bool{}
	for _, v := range got {
		kinds[v.kind] = true
	}
	if !kinds["forbidden-knowledge-ontology-comment"] {
		t.Fatalf("expected forbidden knowledge ontology comment, got %+v", got)
	}
	if !kinds["forbidden-knowledge-ontology-string"] {
		t.Fatalf("expected forbidden knowledge ontology string, got %+v", got)
	}
}

func TestWalker_KnowledgeSurfaceOntologyIdentifiersFail(t *testing.T) {
	src := `package fixture

type Payload struct {
	ProjectID string
	projectID string
	ReleaseID string
	TicketStatus string
	ReviewVerdict string
}

type Client interface {
	Patterns(taskID string, sprintID string)
}
`
	dir := writeTempFile(t, "knowledge_identifiers.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	want := map[string]bool{
		"project_id":     false,
		"release_id":     false,
		"ticket_status":  false,
		"review_verdict": false,
		"task_id":        false,
		"sprint_id":      false,
	}
	for _, v := range got {
		if v.kind != "forbidden-knowledge-ontology-identifier" {
			continue
		}
		if _, ok := want[v.name]; ok {
			want[v.name] = true
		}
	}
	for term, found := range want {
		if !found {
			t.Fatalf("expected identifier violation for %s, got %+v", term, got)
		}
	}
}

func TestWalker_KnowledgeSurfaceOntologyAllowlistPasses(t *testing.T) {
	src := `package fixture

// project_id retained for migration. purity-allow:v8.5 knowledge ontology migration
type SearchFilters struct {
	ProjectID string ` + "`json:\"project_id,omitempty\"`" + ` // purity-allow:v8.5 knowledge ontology migration
}
`
	dir := writeTempFile(t, "knowledge_bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with knowledge ontology allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_KnowledgeSurfaceOntologyIdentifierAllowlistPasses(t *testing.T) {
	src := `package fixture

type Payload struct {
	ProjectID string // purity-allow:v8.5 knowledge ontology migration
}

type Client interface {
	Patterns(projectID string) // purity-allow:v8.5 knowledge ontology migration
}
`
	dir := writeTempFile(t, "knowledge_identifier_bridge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 identifier violations with knowledge ontology allowlist, got %d: %+v", len(got), got)
	}
}

func TestWalker_KnowledgeSurfaceOntologyPluginOwnedAllowed(t *testing.T) {
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins", "example")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	src := `package example

// project_id may appear in plugin-owned knowledge schemas.
type Payload struct {
	Value string ` + "`json:\"project_id,omitempty\"`" + `
}

func Query() string { return "release_id" }
`
	if err := os.WriteFile(filepath.Join(pluginDir, "knowledge_schema.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write plugin fixture: %v", err)
	}
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 knowledge ontology violations in plugin-owned package, got %d: %+v", len(got), got)
	}
}

// --- real internal/plugin and internal/process regression guards ---

// TestWalker_RealInternalPlugin asserts that the real internal/plugin
// directory passes the lint guard. New cloud-shape leakage here should
// be caught at PR time.
func TestWalker_RealInternalPlugin(t *testing.T) {
	root := repoRoot(t)
	got, err := lint(filepath.Join(root, "internal/plugin"))
	if err != nil {
		t.Fatalf("lint real internal/plugin: %v", err)
	}
	if len(got) != 0 {
		var b strings.Builder
		for _, v := range got {
			b.WriteString(v.String())
			b.WriteString("\n")
		}
		t.Fatalf("real internal/plugin has %d purity violations; this test must always be 0:\n%s", len(got), b.String())
	}
}

func TestWalker_RealInternalProcess(t *testing.T) {
	root := repoRoot(t)
	got, err := lint(filepath.Join(root, "internal/process"))
	if err != nil {
		t.Fatalf("lint real internal/process: %v", err)
	}
	if len(got) != 0 {
		var b strings.Builder
		for _, v := range got {
			b.WriteString(v.String())
			b.WriteString("\n")
		}
		t.Fatalf("real internal/process has %d purity violations; this test must always be 0:\n%s", len(got), b.String())
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return root
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatalf("could not find repo root from %s", wd)
		}
		root = parent
	}
}
