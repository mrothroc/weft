package main

import (
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	modeEnforce        = "enforce"
	modeReport         = "report"
	modeHostTestReport = "host-test-report"

	scopeHardGate = "hard-gate"
	scopeFullHost = "full-host"
	scopeCustom   = "custom"
	scopeExtract  = "extraction-target"

	formatText     = "text"
	formatMarkdown = "markdown"
)

// astGateExcludedDirs are host dirs whose IMPORT boundaries the shell
// guard checks but whose vocabulary the AST gate must not check yet. They are
// REMOVED from the shared host-scan scope (host-scan-dirs.txt) for THIS guard
// only. internal/cli carries pre-existing cloud/provider vocabulary
// (forbidden-comment/forbidden-field in cloud_image_digest.go, review_envelope.go
// and tenant_resolution.go); those findings are real but belong to a separate
// cleanup, and adding the dir to the AST scope here would turn lint-core-purity
// red. This is an explicit per-guard exclusion, not a silently narrower scope:
// the exemption names the files' defect class, and
// TestAstGateExclusion_IsExplicitAndReasoned pins that every excluded dir is
// still present in the shared file, so a future edit cannot both drop the dir
// from the shared scope AND keep the exclusion (which would hide it from BOTH
// guards). Dropping this exclusion is the follow-up "Clean the internal/cli
// core-purity vocabulary findings and drop its AST-gate exclusion".
var astGateExcludedDirs = []string{
	"internal/cli",
}

// astScanDirs returns shared with astGateExcludedDirs removed.
func astScanDirs(shared []string) []string {
	var dirs []string
	for _, dir := range shared {
		if !astGateExcludes(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

var hostTestReportScanDirs = []scanDir{
	{path: "core", group: scopeHardGate},
	{path: "internal", group: scopeHardGate},
}

// hardFailNoExemptionDirs is the subset of neutral core/host packages where
// direct plugin, SDLC-domain, and sdlc-contract imports are structurally
// forbidden. These packages are already clean; this list prevents future
// allowlist entries or purity-allow markers from re-opening the dependency
// arrow from generic core back into plugin implementations. POLICY subset, not
// a tree enumeration: ACCEPTED (see docs/architecture/guard-scope-inventory.md).
var hardFailNoExemptionDirs = []string{
	"core",
	"internal/app",
	"internal/daemon",
	"internal/executor",
	"internal/mcp",
	"internal/plugin",
	"internal/process",
	"internal/workspacebinding",
}

// forceToAllowlistPluginImportDirs are the exit-gate packages that are NOT in
// the hard-fail set. For these, inline `// purity-allow:plugin-import:` markers
// are IGNORED so every plugin-import exemption must live in an allowlist FILE,
// where the services-track exit gate (exit_gate.go) can audit its permClass
// (COMPOSITION forbidden; TEST-FIXTURE permitted). Without this, a developer
// could re-open the boundary with an inline marker the exit gate never sees.
// See exit_gate.go header. (internal/sync was removed when the
// dev-test sync was retired and the package deleted.) POLICY list, not a tree
// enumeration: ACCEPTED (see docs/architecture/guard-scope-inventory.md).
var forceToAllowlistPluginImportDirs = []string{
	"internal/cli",
	"internal/pluginruntime",
}

// Remaining live extraction-target host dirs after the entity extraction.
var extractionTargetScanDirs = []string{
	"internal/cli",
	"pkg/c2",
}

var classificationKindOrder = []string{
	"forbidden-import",
	"forbidden-field",
	"forbidden-json-tag",
	"forbidden-literal",
	"forbidden-string",
	"forbidden-comment",
	"forbidden-identifier",
	"forbidden-provider-cloud",
	"forbidden-plugin-import",
	"forbidden-sdlc-contract-import",
	"forbidden-domain-import",
	"forbidden-usage-shape",
}

type scanDir struct {
	path  string
	group string
}

// violation is one line in the report.
type violation struct {
	file        string
	line        int
	kind        string
	name        string
	message     string
	allowlisted bool
}

func (v violation) String() string {
	return fmt.Sprintf("%s:%d: %s: %s — %s", v.file, v.line, v.kind, v.name, v.message)
}

type scopedViolation struct {
	violation
	scopeGroup string
}

type hostTestImport struct {
	file       string
	line       int
	importPath string
}

type cliOptions struct {
	dir    string
	mode   string
	scope  string
	format string
	commit string
}

type purityReport struct {
	commit     string
	dirs       []scanDir
	violations []scopedViolation
	repoRoot   string
}

// domainImportAllowlistDirs maps a generic host directory (relative to the
// repo root) to its per-line pending-purity allowlist. The lint loads each
// file at startup so that subsequent forbidden import findings can be
// exempted on a file:line:import-path basis instead of via the previously
// available broad `// purity-allow:domain-import:...` package-level escape
// hatch (removed in an earlier refactor — see allowlist.go header). Report mode still
// emits these findings and marks them as allowlisted.
var domainImportAllowlistDirs = map[string]string{
	"internal/app":           "tools/lint-core-purity/testdata/allowlist-internal-app.txt",
	"internal/mcp":           "tools/lint-core-purity/testdata/allowlist-internal-mcp.txt",
	"internal/pluginruntime": "tools/lint-core-purity/testdata/allowlist-internal-pluginruntime.txt",
	"internal/servicetest":   "tools/lint-core-purity/testdata/allowlist-internal-servicetest.txt",
}

func repoRelPath(repoRoot, path string) (string, bool) {
	if repoRoot == "" {
		return "", false
	}
	rel, err := filepath.Rel(repoRoot, path)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func isHardFailNoExemptionFile(repoRelPath string) bool {
	for _, dir := range hardFailNoExemptionDirs {
		if repoRelPath == dir || strings.HasPrefix(repoRelPath, dir+"/") {
			return true
		}
	}
	return false
}

func isForceToAllowlistPluginImportFile(repoRelPath string) bool {
	for _, dir := range forceToAllowlistPluginImportDirs {
		if repoRelPath == dir || strings.HasPrefix(repoRelPath, dir+"/") {
			return true
		}
	}
	return false
}

func main() {
	dir := flag.String("dir", "", "comma-separated directories to walk (overrides -scope; used by tests)")
	mode := flag.String("mode", modeEnforce, "mode: enforce, report, or host-test-report")
	scope := flag.String("scope", scopeHardGate, "scope: hard-gate or full-host")
	format := flag.String("format", formatText, "format: text or markdown")
	commit := flag.String("commit", "", "commit label override for markdown reports")
	flag.Parse()

	os.Exit(runCLI(os.Stdout, os.Stderr, cliOptions{
		dir:    *dir,
		mode:   *mode,
		scope:  *scope,
		format: *format,
		commit: *commit,
	}))
}

func runCLI(stdout, stderr io.Writer, opts cliOptions) int {
	if err := validateCLIOptions(opts); err != nil {
		discardFprintf(stderr, "lint-core-purity: %v\n", err)
		return 2
	}

	// Resolve the repo root (the directory holding go.mod) so per-line
	// allowlist keys can be expressed as repo-relative paths regardless of
	// the -dir argument used by tests vs CI.
	repoRoot, err := findRepoRoot()
	if err != nil {
		discardFprintf(stderr, "lint-core-purity: locate repo root: %v\n", err)
		return 2
	}

	if opts.mode == modeHostTestReport {
		imports, err := scanHostTestImports(repoRoot, hostTestReportDirsFor(opts.dir))
		if err != nil {
			discardFprintf(stderr, "lint-core-purity: %v\n", err)
			return 2
		}
		sortHostTestImports(repoRoot, imports)
		writeHostTestImportReport(stdout, repoRoot, imports)
		return 0
	}

	idx := newAllowlistIndex()
	for _, rel := range domainImportAllowlistDirs {
		if err := idx.addFromFile(filepath.Join(repoRoot, rel)); err != nil {
			discardFprintf(stderr, "lint-core-purity: load %s: %v\n", rel, err)
			return 2
		}
	}

	var dirs []scanDir
	if opts.dir != "" {
		dirs = scanDirsFor(opts.dir)
	} else {
		// Load the shared host-scan scope so this AST guard and the shell
		// import guard read ONE list. Loading is local to this run: it never
		// mutates package state, so a fixture-driven run cannot poison a
		// later test.
		shared, err := loadHostScanDirs(repoRoot)
		if err != nil {
			discardFprintf(stderr, "lint-core-purity: %v\n", err)
			return 2
		}
		dirs = scanDirsFrom(opts.scope, shared)
	}
	violations, err := scanDirectories(repoRoot, dirs, idx, opts.mode == modeEnforce)
	if err != nil {
		discardFprintf(stderr, "lint-core-purity: %v\n", err)
		return 2
	}
	sortScopedViolations(repoRoot, violations)

	if opts.mode == modeReport {
		commit := strings.TrimSpace(opts.commit)
		if commit == "" {
			commit, err = gitShortSHA(repoRoot)
			if err != nil {
				discardFprintf(stderr, "lint-core-purity: resolve commit: %v\n", err)
				return 2
			}
		}
		rep := purityReport{
			commit:     commit,
			dirs:       dirs,
			violations: violations,
			repoRoot:   repoRoot,
		}
		if opts.format == formatMarkdown {
			if err := writeMarkdownReport(stdout, rep); err != nil {
				discardFprintf(stderr, "lint-core-purity: write markdown: %v\n", err)
				return 2
			}
			return 0
		}
		writeTextReport(stdout, repoRoot, violations)
		return 0
	}

	// Services-track EXIT GATE: after the AST import scan, lock the
	// services-track boundary at the allowlist level — the production subset
	// must carry zero COMPOSITION-class plugin exemptions (TEST-FIXTURE remains
	// sanctioned; SYNC-COMPOSITION was later abolished).
	// Runs only in enforce mode; report mode is unaffected so report consumers
	// see no behavior change.
	exitGateViolations, err := runExitGate(repoRoot)
	if err != nil {
		discardFprintf(stderr, "lint-core-purity: %v\n", err)
		return 2
	}

	// Host-test ENFORCE gate (R3 G-track): _test.go files in the generic host
	// tree (core/ + internal/) must not import plugins/weft-local either —
	// test code re-coupling the host to the plugin is how production coupling
	// sneaks back in. G1-G3 drove the inventory to zero; this enforce flip
	// keeps it there. There is deliberately NO allowlist for this class: a
	// host test that needs plugin types belongs in plugins/weft-local, or must
	// use the neutral fixtures under internal/testutil.
	hostTestViolations, err := runHostTestEnforce(repoRoot, opts.dir)
	if err != nil {
		discardFprintf(stderr, "lint-core-purity: %v\n", err)
		return 2
	}

	var scopeViolations []violation
	if opts.dir == "" {
		scopeViolations, err = runHostScopeInterpretation(repoRoot)
		if err != nil {
			discardFprintf(stderr, "lint-core-purity: %v\n", err)
			return 2
		}
		if len(scopeViolations) == 0 {
			discardFprintf(stdout, "host-scope-interpretation: checked %d/%d budget files; no unchecked targets\n", len(hostScopeInterpretationPaths), len(hostScopeInterpretationPaths))
		}
	}

	if len(violations) == 0 && len(exitGateViolations) == 0 && len(hostTestViolations) == 0 && len(scopeViolations) == 0 {
		discardFprintln(stdout, "core-purity AST checks OK")
		return 0
	}
	for _, v := range violations {
		discardFprintln(stderr, v.String())
	}
	for _, v := range exitGateViolations {
		discardFprintln(stderr, v.String())
	}
	for _, v := range hostTestViolations {
		discardFprintln(stderr, v.String())
	}
	for _, v := range scopeViolations {
		discardFprintln(stderr, v.String())
	}
	if len(scopeViolations) > 0 {
		discardFprintf(stderr, "host-scope-interpretation: %d violation(s)\n", len(scopeViolations))
	}
	total := len(violations) + len(exitGateViolations) + len(hostTestViolations) + len(scopeViolations)
	discardFprintf(stderr, "lint-core-purity: %d violation(s) detected. See CONTRIBUTING.md 'Core domain neutrality' for the rationale and allowlist syntax.\n", total)
	return 1
}

func discardFprintf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func discardFprintln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func validateCLIOptions(opts cliOptions) error {
	switch opts.mode {
	case modeEnforce, modeReport, modeHostTestReport:
	default:
		return fmt.Errorf("unsupported -mode %q (want %q, %q, or %q)", opts.mode, modeEnforce, modeReport, modeHostTestReport)
	}
	switch opts.scope {
	case scopeHardGate, scopeFullHost:
	default:
		return fmt.Errorf("unsupported -scope %q (want %q or %q)", opts.scope, scopeHardGate, scopeFullHost)
	}
	switch opts.format {
	case formatText, formatMarkdown:
	default:
		return fmt.Errorf("unsupported -format %q (want %q or %q)", opts.format, formatText, formatMarkdown)
	}
	return nil
}

func hostTestReportDirsFor(dirOverride string) []scanDir {
	if strings.TrimSpace(dirOverride) != "" {
		return scanDirsFor(dirOverride)
	}
	return hostTestReportScanDirs
}

// scanDirsFor expands an explicit -dir override into a scan set. It is the
// only caller-supplied scope; every other run derives the set from the shared
// host-scan authority through scanDirsFrom.
func scanDirsFor(dirOverride string) []scanDir {
	var dirs []scanDir
	for _, dir := range strings.Split(dirOverride, ",") {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		dirs = append(dirs, scanDir{path: dir, group: scopeCustom})
	}
	return dirs
}

// scanDirsFrom builds the AST gate's scan set from an explicit shared list, so
// no caller depends on mutable package state.
func scanDirsFrom(scope string, shared []string) []scanDir {
	var dirs []scanDir
	for _, dir := range astScanDirs(shared) {
		dirs = append(dirs, scanDir{path: dir, group: scopeHardGate})
	}
	if scope == scopeFullHost {
		for _, dir := range extractionTargetScanDirs {
			dirs = append(dirs, scanDir{path: dir, group: scopeExtract})
		}
	}
	return dirs
}

func astGateExcludes(dir string) bool {
	for _, excluded := range astGateExcludedDirs {
		if excluded == dir {
			return true
		}
	}
	return false
}

// loadHostScanDirs reads the shared host-scan scope from
// tools/lint-core-purity/host-scan-dirs.txt, anchored at repoRoot so an
// invocation from anywhere reads the same file. It returns the raw shared list
// WITHOUT touching the process globals, so a single run (e.g. a test driving a
// fixture repo through runCLI) cannot corrupt the scope a later test sees. It
// Each entry must supply at least one Go file, including entries later
// excluded from the AST gate.
func loadHostScanDirs(repoRoot string) ([]string, error) {
	path := filepath.Join(repoRoot, "tools", "lint-core-purity", "host-scan-dirs.txt")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read shared host-scan scope %s: %w", path, err)
	}
	var dirs []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		dirs = append(dirs, line)
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("shared host-scan scope %s declares no directory; refusing to scan an empty scope", path)
	}
	for _, dir := range dirs {
		root := filepath.Join(repoRoot, filepath.FromSlash(dir))
		if err := walkGoFiles(root, true, isGoFile, func(string) error { return filepath.SkipAll }); err != nil {
			return nil, fmt.Errorf("shared host-scan scope %s: %w", path, err)
		}
	}
	return dirs, nil
}

func scanDirectories(repoRoot string, dirs []scanDir, idx *allowlistIndex, honorAllowlist bool) ([]scopedViolation, error) {
	var all []scopedViolation
	for _, d := range dirs {
		root, err := resolveScanDir(repoRoot, d.path)
		if err != nil {
			return nil, err
		}

		violations, err := lintWithOptions(root, repoRoot, idx, honorAllowlist, d.group != scopeCustom)
		if err != nil {
			return nil, err
		}
		for _, v := range violations {
			all = append(all, scopedViolation{violation: v, scopeGroup: d.group})
		}
	}
	return all, nil
}

func scanHostTestImports(repoRoot string, dirs []scanDir) ([]hostTestImport, error) {
	var all []hostTestImport
	for _, dir := range dirs {
		root, err := resolveScanDir(repoRoot, dir.path)
		if err != nil {
			return nil, err
		}

		imports, err := scanHostTestImportsInDir(root, dir.group != scopeCustom)
		if err != nil {
			var pathErr *os.PathError
			if dir.group == scopeCustom && errors.As(err, &pathErr) && pathErr.Path == root && os.IsNotExist(pathErr) {
				continue
			}
			return nil, err
		}
		all = append(all, imports...)
	}
	return all, nil
}

func scanHostTestImportsInDir(root string, required bool) ([]hostTestImport, error) {
	var found []hostTestImport
	walkErr := walkGoFiles(root, required, isGoTestFile, func(path string) error {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		for _, spec := range f.Imports {
			importPath := strings.Trim(spec.Path.Value, "`\"")
			if !importPathMatchesRule(importPath, "wefthq.dev/weft/plugins/weft-local") {
				continue
			}
			pos := fset.Position(spec.Path.Pos())
			found = append(found, hostTestImport{
				file:       path,
				line:       pos.Line,
				importPath: importPath,
			})
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return found, nil
}

// runHostTestEnforce converts host test imports of plugins/weft-local into
// enforce-mode violations. It scans the same directories as host-test-report
// mode (honouring the -dir override used by tests) so the inventory and the
// gate can never disagree about scope.
func runHostTestEnforce(repoRoot, dirOverride string) ([]violation, error) {
	imports, err := scanHostTestImports(repoRoot, hostTestReportDirsFor(dirOverride))
	if err != nil {
		return nil, err
	}
	sortHostTestImports(repoRoot, imports)
	violations := make([]violation, 0, len(imports))
	for _, imp := range imports {
		violations = append(violations, violation{
			file:    reportFile(repoRoot, imp.file),
			line:    imp.line,
			kind:    "forbidden-host-test-import",
			name:    imp.importPath,
			message: "host _test.go files must not import plugins/weft-local; use the neutral fixtures under internal/testutil or move the test into plugins/weft-local",
		})
	}
	return violations, nil
}

func sortHostTestImports(repoRoot string, imports []hostTestImport) {
	sort.Slice(imports, func(i, j int) bool {
		li := reportFile(repoRoot, imports[i].file)
		lj := reportFile(repoRoot, imports[j].file)
		if li != lj {
			return li < lj
		}
		if imports[i].line != imports[j].line {
			return imports[i].line < imports[j].line
		}
		return imports[i].importPath < imports[j].importPath
	})
}

func writeHostTestImportReport(w io.Writer, repoRoot string, imports []hostTestImport) {
	for _, imp := range imports {
		discardFprintf(w, "%s:%d: host-test-import: %s\n", reportFile(repoRoot, imp.file), imp.line, imp.importPath)
	}
}

func sortScopedViolations(repoRoot string, violations []scopedViolation) {
	sort.Slice(violations, func(i, j int) bool {
		li := reportFile(repoRoot, violations[i].file)
		lj := reportFile(repoRoot, violations[j].file)
		if li != lj {
			return li < lj
		}
		if violations[i].line != violations[j].line {
			return violations[i].line < violations[j].line
		}
		if violations[i].kind != violations[j].kind {
			return violations[i].kind < violations[j].kind
		}
		if violations[i].name != violations[j].name {
			return violations[i].name < violations[j].name
		}
		return violations[i].message < violations[j].message
	})
}

func gitShortSHA(repoRoot string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(out))
	if commit == "" {
		return "", fmt.Errorf("git rev-parse returned an empty commit")
	}
	return commit, nil
}

func writeTextReport(w io.Writer, repoRoot string, violations []scopedViolation) {
	if len(violations) == 0 {
		discardFprintln(w, "core-purity AST checks OK")
		return
	}
	for _, v := range violations {
		line := v.String()
		if rel := reportFile(repoRoot, v.file); rel != v.file {
			line = strings.Replace(line, v.file, rel, 1)
		}
		if v.allowlisted {
			line += " [allowlisted]"
		}
		discardFprintln(w, line)
	}
	hard, extraction := countByScope(violations)
	discardFprintf(w, "lint-core-purity report: %d violation(s) detected (%d hard-gate, %d extraction-target). Report mode exits 0.\n", len(violations), hard, extraction)
}

func writeMarkdownReport(w io.Writer, rep purityReport) error {
	counts := classificationCounts(rep.violations)
	allowlistedCounts := classificationAllowlistedCounts(rep.violations)
	hard, extraction := countByScope(rep.violations)
	allowlistedTotal := 0
	for _, v := range rep.violations {
		if v.allowlisted {
			allowlistedTotal++
		}
	}

	rw := &reportWriter{w: w}
	rw.println("# Core Purity Dry-Run Report")
	rw.println()
	rw.println("Generated by `go run ./tools/lint-core-purity -mode=report -scope=full-host -format=markdown`.")
	rw.printf("Captured commit: `%s`.\n", markdownEscape(rep.commit))
	rw.printf("Totals: %d violation(s); %d hard-gate, %d extraction-target, %d allowlisted.\n", len(rep.violations), hard, extraction, allowlistedTotal)
	rw.println()

	rw.println("## Scope")
	writeScopeGroup(rw, "Hard-Gate", scopeHardGate, rep.dirs)
	writeScopeGroup(rw, "Extraction Target", scopeExtract, rep.dirs)
	writeScopeGroup(rw, "Custom", scopeCustom, rep.dirs)
	rw.println()

	rw.println("## Classification Counts")
	rw.println()
	rw.println("| Kind | Count | Allowlisted |")
	rw.println("| --- | ---: | ---: |")
	for _, kind := range orderedKinds(counts) {
		rw.printf("| %s | %d | %d |\n", markdownEscape(kind), counts[kind], allowlistedCounts[kind])
	}
	rw.println()

	rw.println("## Inventory")
	rw.println()
	if len(rep.violations) == 0 {
		rw.println("No violations found.")
	} else {
		rw.println("| Scope Group | File | Line | Kind | Name | Allowlisted | Message |")
		rw.println("| --- | --- | ---: | --- | --- | --- | --- |")
		for _, v := range rep.violations {
			rw.printf("| %s | %s | %d | %s | %s | %s | %s |\n",
				markdownEscape(v.scopeGroup),
				markdownEscape(reportFile(rep.repoRoot, v.file)),
				v.line,
				markdownEscape(v.kind),
				markdownEscape(v.name),
				yesNo(v.allowlisted),
				markdownEscape(v.message),
			)
		}
	}
	rw.println()

	rw.println("## Follow-up")
	rw.println()
	offAllowlist := offAllowlistHardGateViolations(rep.violations)
	if len(offAllowlist) == 0 {
		rw.println("None. Hard-gate enforcement is fully active.")
		return rw.err
	}
	for _, v := range offAllowlist {
		rw.printf("- %s:%d %s %s - %s\n",
			markdownEscape(reportFile(rep.repoRoot, v.file)),
			v.line,
			markdownEscape(v.kind),
			markdownEscape(v.name),
			markdownEscape(v.message),
		)
	}
	return rw.err
}

type reportWriter struct {
	w   io.Writer
	err error
}

func (rw *reportWriter) printf(format string, args ...any) {
	if rw.err != nil {
		return
	}
	_, rw.err = fmt.Fprintf(rw.w, format, args...)
}

func (rw *reportWriter) println(args ...any) {
	if rw.err != nil {
		return
	}
	_, rw.err = fmt.Fprintln(rw.w, args...)
}

func writeScopeGroup(w *reportWriter, title, group string, dirs []scanDir) {
	var listed []string
	for _, dir := range dirs {
		if dir.group == group {
			listed = append(listed, dir.path)
		}
	}
	if len(listed) == 0 {
		return
	}
	sort.Strings(listed)
	w.printf("\n### %s\n", title)
	for _, dir := range listed {
		w.printf("- `%s`\n", markdownEscape(dir))
	}
}

func classificationCounts(violations []scopedViolation) map[string]int {
	counts := map[string]int{}
	for _, v := range violations {
		counts[v.kind]++
	}
	return counts
}

func classificationAllowlistedCounts(violations []scopedViolation) map[string]int {
	counts := map[string]int{}
	for _, v := range violations {
		if v.allowlisted {
			counts[v.kind]++
		}
	}
	return counts
}

func orderedKinds(counts map[string]int) []string {
	seen := map[string]bool{}
	var out []string
	for _, kind := range classificationKindOrder {
		out = append(out, kind)
		seen[kind] = true
	}
	var extra []string
	for kind := range counts {
		if !seen[kind] {
			extra = append(extra, kind)
		}
	}
	sort.Strings(extra)
	out = append(out, extra...)
	return out
}

func countByScope(violations []scopedViolation) (hardGate, extractionTarget int) {
	for _, v := range violations {
		switch v.scopeGroup {
		case scopeHardGate:
			hardGate++
		case scopeExtract:
			extractionTarget++
		}
	}
	return hardGate, extractionTarget
}

func offAllowlistHardGateViolations(violations []scopedViolation) []scopedViolation {
	var out []scopedViolation
	for _, v := range violations {
		if v.scopeGroup == scopeHardGate && !v.allowlisted {
			out = append(out, v)
		}
	}
	return out
}

func reportFile(repoRoot, path string) string {
	if repoRoot != "" {
		if rel, err := filepath.Rel(repoRoot, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}

func markdownEscape(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return s
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}
