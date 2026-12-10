// Package code provides the weft-local plugin's deterministic code-review
// gates: StaticGate (file integrity, hardcoded secrets, TODO/FIXME, missing
// companion test, long functions) and GeneratedClientGate (BFF dirs must use
// generated OpenAPI client).
//
// The canonical implementation lives here in the plugin. It previously lived
// at wefthq.dev/weft/core/gates/code/static.go; a thin deprecation
// shim remains at that import path to keep external vendored builds
// compiling until they cut over to this package directly.
//
// The package returns []gate.Finding (internal/gate) from its public Check
// methods so the seven existing weft-side consumers (cli, app, plugin tests,
// gateprovider, runtimeinit, tools) continue to compile unchanged. The same
// gate.Finding / gate.Dimension / gate.Score primitives back the internal
// scoring helpers, eliminating the parallel-definitions hop the previous
// core/gates/code carried. This is functionally equivalent for the static
// gate's use case (no severity_cap mode), and aligns with the
// "single source of truth per primitive" direction.
package code

import (
	"bufio"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

// DefaultThreshold is the minimum score (0-100) for code to be APPROVED.
// Below this threshold, the disposition is NEEDS_REVISION.
const DefaultThreshold = 70.0

// Disposition constants. Re-declared rather than aliased so callers can refer
// to them as code.DispositionApproved / code.DispositionNeedsRevision without
// pulling in internal/gate. Values are identical to gate.DispositionApproved /
// gate.DispositionNeedsRevision and the two are interchangeable wherever
// either is accepted.
const (
	DispositionApproved      = "APPROVED"
	DispositionNeedsRevision = "NEEDS_REVISION"
)

// Gate defines the typed static-gate contract used by this package.
//
// The exported Check returns []gate.Finding so the seven weft-side consumers
// receive the internal/gate.Finding shape they already expect. A later
// refactor will retire internal/gate and at that point this contract collapses
// with the review.Finding shape from plugins/weft-local/internal/review.
type Gate[T any] interface {
	Name() string
	Check(ctx context.Context, artifact T) ([]gate.Finding, error)
}

// CodeDimensions defines the scoring dimensions for code quality evaluation.
// Category fields in findings must match these Name values exactly so the
// scoring system can map findings to their corresponding dimensions.
//
// Typed as []gate.Dimension so the value is directly assignable to the
// JSONGateSpec.Dimensions field that the gate registry expects. This was the
// public type before the move to this package and is preserved verbatim.
var CodeDimensions = []gate.Dimension{
	{Name: "Security", Weight: 0.25},
	{Name: "Code Quality", Weight: 0.25},
	{Name: "Testing", Weight: 0.20},
	{Name: "Best Practices", Weight: 0.20},
	{Name: "File Integrity", Weight: 0.10},
}

// Finding aliases gate.Finding so callers reaching for code.Finding (including
// external vendored callers via the deprecation shim at core/gates/code/)
// continue to compile against the same struct shape they used previously.
// The alias is exact: code.Finding and gate.Finding are interchangeable.
type Finding = gate.Finding

// Dimension aliases gate.Dimension for the same reason as Finding above. The
// alias keeps code.Dimension constructible by callers that did so before the
// move while letting the canonical scoring helpers operate on a single type.
type Dimension = gate.Dimension

// CodeFile represents a single source file to be evaluated. It aliases the
// canonical sourcefile.File whose path/content json tags are the gate-protocol
// wire contract.
type CodeFile = sourcefile.File

// CodeInput captures the code files and optional task context needed by code gates.
type CodeInput struct {
	// Files is the list of code files to evaluate.
	Files []CodeFile
	// Task is the optional task this code belongs to (for context).
	Task any
	// Focus is the review focus area (e.g., "security", "performance", "all").
	// Used by CloudCodeGate to pass guidance to the review service.
	Focus string
	// ProjectName provides project-level context for cloud reviews.
	ProjectName string
	// Guidance is a free-text description of what was implemented, injected as
	// primary review context into LLM prompts during Phase 1 framework generation.
	Guidance string
	// ProjectID optionally scopes the review to a specific project's data for
	// project-aware framework generation.
	ProjectID string
	// ReleaseID optionally narrows review context to release-specific acceptance
	// criteria.
	ReleaseID string
	// Root optionally scopes the review agent's file exploration to a specific
	// directory. Must be in the configured review_roots allowlist.
	Root string
}

// AWS access key IDs retain their independent credential-format check.
// Generic secret-named literals use the policy in secret_values.go instead.
var awsAccessKeyPattern = regexp.MustCompile(`(?i)AKIA[0-9A-Z]{16}`)

// todoFixmePattern matches TODO and FIXME comments.
var todoFixmePattern = regexp.MustCompile(`(?i)\b(TODO|FIXME)\b`)

// maxFunctionLines is the maximum number of lines a function should have.
const maxFunctionLines = 100

const (
	scannerInitialBufferSize = 1024 * 1024
	scannerMaxBufferSize     = 64 * 1024 * 1024
)

// StaticGate checks code files for common static analysis issues:
// file integrity, security (hardcoded secrets), code quality (TODO/FIXME),
// testing (missing companion test files), and best practices (long functions).
type StaticGate struct{}

// NewStaticGate creates a new StaticGate.
func NewStaticGate() *StaticGate {
	return &StaticGate{}
}

// Name returns the human-readable identifier for this gate.
func (g *StaticGate) Name() string {
	return "code-static"
}

// Check evaluates the code files and returns findings for any issues detected.
// Raw line-based checks share one scanner per file so large review artifacts are
// scanned once while each check remains isolated behind its own line handler.
func (g *StaticGate) Check(_ context.Context, input CodeInput) ([]gate.Finding, error) {
	findings, _ := g.CheckWithResults(input)
	return findings, nil
}

// CheckWithResults reports coverage for the diagnostic path, which can return
// findings even when an individual scan or Go parse could not finish.
func (g *StaticGate) CheckWithResults(input CodeInput) ([]gate.Finding, []gate.StructuralCheck) {
	var findings []gate.Finding
	var report staticCheckReport
	filesByPath := make(map[string]struct{}, len(input.Files))
	for _, f := range input.Files {
		filesByPath[f.Path] = struct{}{}
	}

	for _, file := range input.Files {
		findings = append(findings, checkFileIntegrity(file)...)
		report.record(fileIntegrity, "")
		checks := lineChecksForFile(file)
		lineFindings, err := diagnosticLineFindings(file, checks...)
		findings = append(findings, lineFindings...)
		for _, check := range checks {
			reason := ""
			if err != nil {
				reason = "A line scan could not complete."
			}
			report.record(check.id, reason)
		}
		if hasCompanionTestCheck(file) {
			findings = append(findings, checkTesting(file, filesByPath)...)
			report.record(companionTestPresence, "")
		}
		if isGoFile(file) {
			fset, parsed, parseErr := parseGoFile(file)
			if parseErr != nil {
				findings = append(findings, gate.Finding{
					Severity:       "INFO",
					Category:       "Best Practices",
					Message:        fmt.Sprintf("skipped: parse error on %s: %v", file.Path, parseErr),
					Recommendation: new("Fix the Go parse error so best-practices checks can inspect the file"),
				})
				report.record(goSyntaxAndLength, "A Go parse failed. Function-length inspection was incomplete.")
			} else {
				findings = append(findings, checkBestPractices(file, fset, parsed)...)
				report.record(goSyntaxAndLength, "")
			}
		}
	}

	return findings, report.results()
}

// checkFileIntegrity verifies that the review input identifies the file being
// checked. The gate operates on in-memory review artifacts, so it must not
// assume those files exist on the worker filesystem.
func checkFileIntegrity(file CodeFile) []gate.Finding {
	if strings.TrimSpace(file.Path) == "" {
		return []gate.Finding{{
			Severity:       "CRITICAL",
			Category:       "File Integrity",
			Message:        "code review input includes a file with an empty path",
			Recommendation: new("Include the repository-relative file path in the review input"),
		}}
	}
	return nil
}

type lineCheck struct {
	id                        staticCheckID
	category                  string
	scanFailureRecommendation string
	handle                    func(file CodeFile, line string, lineNum int) (gate.Finding, bool)
}

var securityLineCheck = lineCheck{
	id:                        secretPatterns,
	category:                  "Security",
	scanFailureRecommendation: "Inspect the file manually; the security scan did not complete",
	handle:                    checkSecurityLine,
}

var codeQualityLineCheck = lineCheck{
	id:                        markerPatterns,
	category:                  "Code Quality",
	scanFailureRecommendation: "Inspect the file manually; the code-quality scan did not complete",
	handle:                    checkCodeQualityLine,
}

var defaultLineChecks = []lineCheck{securityLineCheck, codeQualityLineCheck}
var testFileLineChecks = []lineCheck{codeQualityLineCheck}

func lineChecksForFile(file CodeFile) []lineCheck {
	if strings.HasSuffix(file.Path, "_test.go") {
		return testFileLineChecks
	}
	return defaultLineChecks
}

func checkLineFindings(file CodeFile, checks ...lineCheck) []gate.Finding {
	findings, _ := diagnosticLineFindings(file, checks...)
	return findings
}

func diagnosticLineFindings(file CodeFile, checks ...lineCheck) ([]gate.Finding, error) {
	findings, err := checkLineFindingsComplete(context.Background(), file, checks...)
	if err != nil {
		for _, check := range checks {
			findings = append(findings, gate.Finding{Severity: "CRITICAL", Category: check.category, Message: fmt.Sprintf("%s: scan failed: %v", file.Path, err), Recommendation: new(check.scanFailureRecommendation)})
		}
	}
	return findings, err
}
func checkLineFindingsComplete(ctx context.Context, file CodeFile, checks ...lineCheck) ([]gate.Finding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return nil, nil
	}

	var findings []gate.Finding
	scanner := bufio.NewScanner(strings.NewReader(file.Content))
	configureScanner(scanner)
	lineNum := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return findings, err
		}
		lineNum++
		line := scanner.Text()
		for _, check := range checks {
			if finding, ok := check.handle(file, line, lineNum); ok {
				findings = append(findings, finding)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return findings, err
	}
	if err := ctx.Err(); err != nil {
		return findings, err
	}
	return findings, nil
}

func checkSecurityLine(file CodeFile, line string, lineNum int) (gate.Finding, bool) {
	severity := "CRITICAL"
	if !awsAccessKeyPattern.MatchString(line) {
		severity = secretLiteralSeverity(line)
	}
	if severity == "" {
		return gate.Finding{}, false
	}
	message := "potential hardcoded secret detected"
	recommendation := "Move secrets to environment variables or a secret manager"
	if severity == "INFO" {
		message = "secret-named literal without credential-value evidence"
		recommendation = "Verify the literal's purpose; a secret name or setting is not credential material"
	}
	return gate.Finding{
		Severity: severity, Category: "Security",
		Message:        fmt.Sprintf("%s:%d: %s", file.Path, lineNum, message),
		Recommendation: new(recommendation),
	}, true
}

func checkCodeQualityLine(file CodeFile, line string, lineNum int) (gate.Finding, bool) {
	if matches := todoFixmePattern.FindStringSubmatch(line); matches != nil {
		return gate.Finding{
			Severity:       "MEDIUM",
			Category:       "Code Quality",
			Message:        fmt.Sprintf("%s:%d: %s comment found", file.Path, lineNum, matches[1]),
			Recommendation: new("Resolve or remove the comment before merging"),
		}, true
	}
	return gate.Finding{}, false
}

func configureScanner(scanner *bufio.Scanner) {
	scanner.Buffer(make([]byte, 0, scannerInitialBufferSize), scannerMaxBufferSize)
}

// checkTesting checks whether a companion _test.go file exists for Go source
// files. Only checks .go files that are not themselves test files.
//
// It first searches the submitted file set (input.Files), then falls back to
// checking the filesystem for a sibling test file at the same path. In the real
// CLI / gate-protocol path, file.Path is absolute and cleaned, so the fallback
// resolves the sibling test relative to the source file's own directory
// regardless of the invocation cwd. The filesystem fallback is intentionally
// limited to absolute paths: a relative file.Path would resolve against the
// process cwd (the daemon's frozen-at-startup directory, not the caller's
// worktree), which would make the check cwd-dependent and could let an
// unrelated <name>_test.go in that cwd spuriously suppress the finding. For
// relative/in-memory inputs the check therefore stays hermetic — submitted-set
// only.
func checkTesting(file CodeFile, filesByPath map[string]struct{}) []gate.Finding {
	testPath := strings.TrimSuffix(file.Path, ".go") + "_test.go"

	// Check if companion test is in the provided file set.
	if _, ok := filesByPath[testPath]; ok {
		return nil
	}

	// Filesystem fallback, only for absolute paths so resolution is anchored to
	// the source file's own directory and never to the process cwd.
	if filepath.IsAbs(testPath) {
		if info, err := os.Stat(testPath); err == nil && !info.IsDir() {
			return nil
		}
	}

	return []gate.Finding{{
		Severity:       "MEDIUM",
		Category:       "Testing",
		Message:        fmt.Sprintf("%s: no companion test file %q found", file.Path, testPath),
		Recommendation: new("Add a test file with unit tests for this source file"),
	}}
}

func isGoFile(file CodeFile) bool {
	return strings.HasSuffix(file.Path, ".go")
}

func hasCompanionTestCheck(file CodeFile) bool {
	return isGoFile(file) && !strings.HasSuffix(file.Path, "_test.go")
}

func parseGoFile(file CodeFile) (*token.FileSet, *ast.File, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file.Path, file.Content, 0)
	return fset, f, err
}

// checkBestPractices detects functions exceeding maxFunctionLines lines using
// the parsed AST, including multi-line signatures and braces in comments.
func checkBestPractices(file CodeFile, fset *token.FileSet, f *ast.File) []gate.Finding {
	var findings []gate.Finding
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			return true
		}

		startLine := fset.Position(fn.Pos()).Line
		endLine := fset.Position(fn.End()).Line
		funcLen := endLine - startLine + 1

		if funcLen > maxFunctionLines {
			name := fn.Name.Name
			findings = append(findings, gate.Finding{
				Severity:       "LOW",
				Category:       "Best Practices",
				Message:        fmt.Sprintf("%s:%d: function %s is %d lines (max %d)", file.Path, startLine, name, funcLen, maxFunctionLines),
				Recommendation: new("Break the function into smaller, focused functions"),
			})
		}
		return true
	})

	return findings
}

// Compile-time assertion that StaticGate implements Gate[CodeInput].
var _ Gate[CodeInput] = (*StaticGate)(nil)

// ── GeneratedClientGate ─────────────────────────────────────────────────

// GeneratedClientGate checks that BFF-layer code uses a generated OpenAPI
// client (gen/ subdirectory) rather than hand-rolling HTTP calls. This gate
// catches the failure mode where agents bypass the generated client, losing
// type safety, tenant header injection, and request editor middleware.
//
// The gate fires when reviewed files are in a */bff/ directory. It checks:
//  1. The review input includes at least one gen/*.go file
//  2. At least one reviewed BFF file imports the gen package
type GeneratedClientGate struct{}

func NewGeneratedClientGate() *GeneratedClientGate { return &GeneratedClientGate{} }

func (g *GeneratedClientGate) Name() string { return "code-generated-client" }

func (g *GeneratedClientGate) Check(_ context.Context, input CodeInput) ([]gate.Finding, error) {
	// Group reviewed files by their BFF parent directory.
	bffDirs := map[string][]CodeFile{}
	for _, f := range input.Files {
		dir := extractBFFDir(f.Path)
		if dir != "" {
			bffDirs[dir] = append(bffDirs[dir], f)
		}
	}

	if len(bffDirs) == 0 {
		return nil, nil // no BFF files in this review
	}

	// Precompute, in a single pass over the review input, the set of BFF
	// directories that ship a generated-client gen/*.go file. This turns the
	// per-directory presence check from O(D*N) (re-scanning every file for each
	// BFF dir) into an O(1) map lookup inside the loop below.
	dirsWithGenClient := generatedClientDirs(bffDirs, input.Files)

	// Iterate BFF directories in sorted order so the emitted findings have a
	// deterministic order regardless of map iteration order.
	dirs := make([]string, 0, len(bffDirs))
	for dir := range bffDirs {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var findings []gate.Finding
	for _, dir := range dirs {
		files := bffDirs[dir]
		if !dirsWithGenClient[dir] {
			findings = append(findings, gate.Finding{
				Severity:       "CRITICAL",
				Category:       "Best Practices",
				Message:        fmt.Sprintf("BFF directory %s has no gen/*.go generated OpenAPI client file in the review input", dir),
				Recommendation: new("Generate a typed HTTP client using oapi-codegen from the OpenAPI spec. Hand-rolled HTTP loses type safety, tenant header injection, and request editor middleware."),
			})
			continue
		}

		// Check if any reviewed BFF file imports the gen package.
		importsGen := false
		for _, f := range files {
			if importsGeneratedClient(f, dir) {
				importsGen = true
				break
			}
		}
		if !importsGen {
			findings = append(findings, gate.Finding{
				Severity:       "HIGH",
				Category:       "Best Practices",
				Message:        fmt.Sprintf("BFF files in %s do not import the gen/ package — likely hand-rolling HTTP instead of using the generated client", dir),
				Recommendation: new("Use the generated OpenAPI client methods (e.g., client.GetTask, client.ListTasks) instead of constructing HTTP requests manually."),
			})
		}
	}

	return findings, nil
}

// importsGeneratedClient reports whether file imports the generated
// OpenAPI client that belongs to the given BFF directory.
//
// The match is scoped to the reviewed BFF directory's OWN gen/ subpackage
// (importPath ends with "<bffDir>/gen"), NOT any import path whose final
// segment happens to be "gen". The bare "/gen" suffix heuristic this
// replaces false-positived on unrelated packages — e.g. internal/codegen/gen,
// or a different generator's protos/gen — concluding a BFF file used the
// generated client when it imported something else entirely.
//
// The "imp == target || HasSuffix(imp, '/'+target)" form enforces a path
// SEGMENT boundary so e.g. bffDir "internal/bff" does not match
// "someother/notinternal/bff/gen" prefix-wise nor "mybff/gen" suffix-wise.
// This stays a heuristic: the gate sees CodeInput only (no go.mod), so it
// cannot prove module ownership when two modules share an identical trailing
// repo path — an accepted limitation, with hasGeneratedClientFile already
// requiring an actual gen/*.go file in the reviewed BFF dir.
func importsGeneratedClient(file CodeFile, bffDir string) bool {
	if !strings.HasSuffix(file.Path, ".go") {
		return false
	}

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file.Path, file.Content, parser.ImportsOnly)
	if err != nil {
		return false
	}

	target := strings.TrimRight(normalizeReviewPath(bffDir), "/") + "/gen"
	for _, spec := range f.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imp := normalizeReviewPath(importPath)
		if imp == target || strings.HasSuffix(imp, "/"+target) {
			return true
		}
	}
	return false
}

// generatedClientDirs returns the subset of the supplied BFF directories that
// have at least one generated-client gen/*.go file (excluding _test.go) present
// in allFiles. It scans allFiles once and tests each file against every BFF
// directory's gen/ prefix, so the whole presence map is built in a single pass
// rather than re-scanning allFiles per directory.
func generatedClientDirs(bffDirs map[string][]CodeFile, allFiles []CodeFile) map[string]bool {
	prefixes := make(map[string]string, len(bffDirs))
	for dir := range bffDirs {
		prefixes[dir] = strings.TrimRight(normalizeReviewPath(dir), "/") + "/gen/"
	}
	result := make(map[string]bool, len(bffDirs))
	for _, f := range allFiles {
		path := normalizeReviewPath(f.Path)
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		for dir, genPrefix := range prefixes {
			if result[dir] {
				continue
			}
			if strings.HasPrefix(path, genPrefix) {
				result[dir] = true
			}
		}
	}
	return result
}

// extractBFFDir returns the BFF parent directory if the file path contains "/bff/"
// but is not in the gen/ subdirectory or a test file. Returns empty string otherwise.
func extractBFFDir(path string) string {
	path = normalizeReviewPath(path)
	if strings.HasSuffix(path, "_test.go") {
		return ""
	}
	if strings.HasPrefix(path, "bff/") {
		rest := strings.TrimPrefix(path, "bff/")
		if strings.HasPrefix(rest, "gen/") {
			return ""
		}
		return "bff"
	}
	// Find the /bff/ segment in the path.
	idx := strings.Index(path, "/bff/")
	if idx < 0 {
		// Check if path ends with /bff (no trailing content means the dir itself).
		if strings.HasSuffix(path, "/bff") {
			return path
		}
		return ""
	}
	bffDir := path[:idx+4] // includes trailing /bff
	// Skip files inside gen/ subdirectory.
	rest := path[idx+5:]
	if strings.HasPrefix(rest, "gen/") {
		return ""
	}
	return bffDir
}

func normalizeReviewPath(path string) string {
	return strings.ReplaceAll(path, "\\", "/")
}

var _ Gate[CodeInput] = (*GeneratedClientGate)(nil)

// Score calculates a weighted score from findings and dimensions. It delegates
// to gate.Score so a single scoring algorithm backs every consumer of this
// package, including the deprecation shim at core/gates/code/.
func Score(findings []gate.Finding, dimensions []gate.Dimension) float64 {
	return gate.Score(findings, dimensions)
}

// DeriveDisposition returns APPROVED when score meets threshold.
// The scoring mode is inferred from the threshold value using the legacy
// heuristic (1 < t <= 24 → severity-cap). Prefer
// gate.DeriveDispositionWithPolicy when an explicit ScoringPolicy is available.
func DeriveDisposition(score float64, threshold float64) string {
	return gate.DeriveDispositionWithPolicy(score, gate.ScoringPolicyFromThreshold(threshold))
}

// SeverityCost re-exports gate.SeverityCost so callers reaching for
// code.SeverityCost (including external vendored callers via the
// deprecation shim) keep getting the canonical penalty map.
var SeverityCost = gate.SeverityCost
