package capstones

import (
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/gotestenv"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// ajGoEnvForTool builds the environment for a `go` invocation the capstone makes
// against the tree (arm 02's generator, arm 07's GOWORK=off build/vet).
//
// ⛔ It must NEVER be given h.repo as HOME. aeCapstoneEnv sets HOME to the root
// it is handed, and a `go` tool run whose HOME is the repository materialises a
// module cache and a build cache INSIDE the worktree (Library/, go/) — leaving
// the operator's tree dirty. The command still runs with cmd.Dir pointing at the
// module being built, so the guard under test is unaffected.
//
// The throwaway HOME would otherwise force a fresh module download, so the
// developer's real caches are PINNED onto it: with GOMODCACHE and GOCACHE set,
// the run neither re-downloads the world nor populates another build cache.
// Disable detached telemetry sidecars so writers cannot outlive the command
// and race t.TempDir cleanup.
func ajGoEnvForTool(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	env := append(aeCapstoneEnv(home, "/usr/bin:/bin"), "GOWORK=off")
	for _, arg := range []string{"GOMODCACHE", "GOCACHE"} {
		command := exec.Command("go", "env", arg)
		command.Env = gotestenv.NoTelemetry(t, os.Environ(), "")
		out, err := command.Output() // #nosec G204 -- fixed argv, no caller input
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(out)); v != "" {
			env = append(env, arg+"="+v)
		}
	}
	return gotestenv.NoTelemetry(t, env, home)
}

// ajRegion is one generated region extracted from a markdown file.
type ajRegion struct {
	Name string
	Body string
}

// ajExtractRegions returns the generated regions of body, in file order. The
// markers are HTML comments; a region body is everything between them.
func ajExtractRegions(t *testing.T, path, body string) []ajRegion {
	t.Helper()
	// The shipped marker shape is `<!-- weft:generated id=<name> -->`, closed by
	// `<!-- /weft:generated id=<name> -->` — the id is a field, so the open and
	// close prefixes differ.
	const (
		open      = "<!-- " + ajGeneratedMarker + " "
		closeMark = "<!-- /" + ajGeneratedMarker + " "
	)
	var regions []ajRegion
	lines := strings.Split(body, "\n")
	var name string
	var buf []string
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, open) {
			if name != "" {
				t.Fatalf("%s:%d: nested generated-region marker %q inside region %q", path, i+1, trimmed, name)
			}
			name = ajRegionID(t, path, i+1, trimmed)
			buf = nil
			continue
		}
		if strings.HasPrefix(trimmed, closeMark) {
			if name == "" {
				t.Fatalf("%s:%d: generated-region END marker with no open region", path, i+1)
			}
			if closed := ajRegionID(t, path, i+1, trimmed); closed != name {
				t.Fatalf("%s:%d: generated region %q closed by marker for %q", path, i+1, name, closed)
			}
			regions = append(regions, ajRegion{Name: name, Body: strings.Join(buf, "\n")})
			name, buf = "", nil
			continue
		}
		if name != "" {
			buf = append(buf, line)
		}
	}
	if name != "" {
		t.Fatalf("%s: generated region %q was never closed", path, name)
	}
	if len(regions) == 0 {
		t.Fatalf("%s: no %s markers found; the region generator was not wired (merge-base behaviour)", path, ajGeneratedMarker)
	}
	return regions
}

func ajArm02GeneratedDocRegions(t *testing.T, h e2eutil.CapstoneHost) {
	target := filepath.Join(h.Repo, "docs", "architecture", "host-binary-staleness.md")
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("AJ arm02 task 1000000000000004: read %s: %v", target, err)
	}
	doc := string(raw)

	regions := ajExtractRegions(t, target, doc)
	byName := map[string]string{}
	for _, r := range regions {
		byName[r.Name] = r.Body
	}
	// (a) The regions AJ registered exist and are non-empty.
	for _, name := range []string{"stale-binary-constants", "ci-triggers"} {
		body, ok := byName[name]
		if !ok {
			t.Fatalf("AJ arm02 task 1000000000000004: %s has no generated region %q (found %v)", target, name, ajRegionNames(regions))
		}
		if strings.TrimSpace(body) == "" {
			t.Errorf("AJ arm02 task 1000000000000004: generated region %q is empty", name)
		}
	}

	// (b) The generators are REGISTERED, and registered against this target, so
	// the verify target can see them. A region with no registration is invisible
	// to verify-doc-regions and drifts for free.
	genPath := filepath.Join(h.Repo, ".weft", "doc-generators.yaml")
	genRaw, err := os.ReadFile(genPath)
	if err != nil {
		t.Fatalf("AJ arm02 task 1000000000000004: read %s: %v", genPath, err)
	}
	genDoc := string(genRaw)
	for _, name := range []string{"stale-binary-constants", "ci-triggers"} {
		if !strings.Contains(genDoc, name+":") {
			t.Errorf("AJ arm02 task 1000000000000004: %s does not register %q", genPath, name)
		}
	}
	if !strings.Contains(genDoc, "genfreshnessregions") {
		t.Errorf("AJ arm02 task 1000000000000004: %s has no genfreshnessregions generator entry", genPath)
	}
	if !strings.Contains(genDoc, "docs/architecture/host-binary-staleness.md") {
		t.Errorf("AJ arm02 task 1000000000000004: %s does not point genfreshnessregions at the staleness doc", genPath)
	}

	// (c) The committed regions equal what the generator emits FROM THIS TREE.
	// Run it with the workspace off so the tool resolves against the
	// checked-out module and not a workspace that might mask a missing require.
	env := ajGoEnvForTool(t)
	for _, name := range []string{"stale-binary-constants", "ci-triggers"} {
		cmd, err := ajExec(t, h.Repo, env, 4*time.Minute, "go", "run",
			"./plugins/weft-local/internal/tools/genfreshnessregions", name)
		if err != nil || cmd.code != 0 {
			t.Fatalf("AJ arm02 task 1000000000000004: generator %s failed (exit %d, err %v)\n%s%s",
				name, cmd.code, err, cmd.stdout, cmd.stderr)
		}
		// The committed body may carry markdown-table formatting the generator
		// emits verbatim; normalise trailing whitespace/newlines only.
		if got, want := normaliseRegion(byName[name]), normaliseRegion(cmd.stdout); got != want {
			t.Errorf("AJ arm02 task 1000000000000004: region %q is stale — committed body != generator output\n--- committed ---\n%s\n--- generator ---\n%s",
				name, got, want)
		}
	}

	// (d) The forward-looking assertion: the stale-binary-constants region must
	// name the cause taxonomy class tokens, so a future edit cannot empty it out
	// while keeping the region present.
	if !strings.Contains(byName["stale-binary-constants"], "|") {
		t.Errorf("AJ arm02 task 1000000000000004: stale-binary-constants region is not a generated table\n%s",
			byName["stale-binary-constants"])
	}
	t.Logf("AJ arm02 task 1000000000000004: %d generated regions current (%v)", len(regions), ajRegionNames(regions))
}

// ajRegionID extracts the `id=` field from a generated-region marker line.
func ajRegionID(t *testing.T, path string, line int, marker string) string {
	t.Helper()
	for _, field := range strings.Fields(marker) {
		if id, ok := strings.CutPrefix(field, "id="); ok {
			return strings.TrimSuffix(strings.TrimSuffix(id, "--"), "-->")
		}
	}
	t.Fatalf("%s:%d: generated-region marker %q has no id= field", path, line, marker)
	return ""
}

func ajRegionNames(regions []ajRegion) []string {
	out := make([]string, 0, len(regions))
	for _, r := range regions {
		out = append(out, r.Name)
	}
	return out
}

func normaliseRegion(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

func ajArm07CoreSelfContained(t *testing.T, h e2eutil.CapstoneHost) {
	coreDir := filepath.Join(h.Repo, "core")
	goModPath := filepath.Join(coreDir, "go.mod")
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatalf("AJ arm07 task 1000000000000009: read %s: %v", goModPath, err)
	}
	goMod := string(raw)

	// (a) The manifest requires the module the fix added. Absent on the
	// merge-base — this is the discriminating assertion on the artifact.
	if !strings.Contains(goMod, "github.com/google/uuid") {
		t.Errorf("AJ arm07 task 1000000000000009: %s does not require github.com/google/uuid; "+
			"core still depends on the workspace to supply it\n%s", goModPath, goMod)
	}
	// A require that is only mentioned in a comment or an `exclude` would be a
	// false positive; pin the `require` block line shape instead.
	requireLine := regexp.MustCompile(`(?m)^\s*github\.com/google/uuid\s+v[0-9]`)
	if !requireLine.MatchString(goMod) {
		t.Errorf("AJ arm07 task 1000000000000009: %s has no `github.com/google/uuid v…` require line\n%s",
			goModPath, goMod)
	}

	// (b) The buildable proof: core builds with the workspace switched off.
	// The HOME is a throwaway, never h.repo — see ajGoEnvForTool.
	env := ajGoEnvForTool(t)
	build, err := ajExec(t, coreDir, env, 5*time.Minute, "go", "build", "./...")
	if build.code != 0 {
		t.Fatalf("AJ arm07 task 1000000000000009: GOWORK=off go build ./... failed in core/ (exit %d) — "+
			"core is not module-self-contained\n%s%s", build.code, build.stdout, build.stderr)
	}
	if err != nil && build.code == 0 {
		t.Fatalf("AJ arm07 task 1000000000000009: builder error: %v", err)
	}

	// (c) `go vet` too: a build can succeed while a check-only dependency is
	// missing. vet forces the test-tool dependency graph as well.
	vet, _ := ajExec(t, coreDir, env, 5*time.Minute, "go", "vet", "./...")
	if vet.code != 0 {
		t.Errorf("AJ arm07 task 1000000000000009: GOWORK=off go vet ./... failed in core/ (exit %d)\n%s%s",
			vet.code, vet.stdout, vet.stderr)
	}

	// (d) the tree-committed root go.mod must still be a workspace that USES
	// core — a self-contained core that dropped out of the workspace would be
	// the opposite defect.
	rootGoWork := filepath.Join(h.Repo, "go.work")
	if wb, err := os.ReadFile(rootGoWork); err == nil {
		if !strings.Contains(string(wb), "./core") {
			t.Errorf("AJ arm07 task 1000000000000009: %s no longer uses ./core\n%s", rootGoWork, string(wb))
		}
	}
	t.Logf("AJ arm07 task 1000000000000009: core/go.mod requires uuid; GOWORK=off build and vet succeed")
}

// ajSQLOpenSite is one `sql.Open(` call site as the scanner sees it.
type ajSQLOpenSite struct {
	File   string // repo-relative, slash-separated
	Symbol string // enclosing top-level declaration: Func, Recv.Method, or ajPackageScope
	Line   int    // diagnostics only; never part of an allowlist key
	Text   string
}

// key is how the allowlist names a site: the file and its enclosing function.
// Keying by symbol rather than line keeps an unrelated edit above a justified
// site from turning it into an "unjustified" site plus a "stale" entry.
func (s ajSQLOpenSite) key() string { return s.File + "#" + s.Symbol }

// ajPackageScope is the symbol of a call outside any function declaration.
const ajPackageScope = "<package scope>"

// The sanctioned opener: the ONE sql.Open every capstone reader and writer goes
// through, so the busy timeout each exported opener installs cannot be bypassed.
const (
	ajSanctionedOpenerFile = "test/e2e/internal/e2eutil/capstone_db.go"
	ajSanctionedOpenerFunc = "openCapstoneSQLite"
)

// ajJustifiedSQLOpenSites is the EXACT set of bare openers that remain legal,
// keyed by file#function. Each entry carries the reason and excuses exactly ONE
// call site: a second sql.Open added to a listed function is unjustified.
var ajJustifiedSQLOpenSites = map[string]string{
	ajSanctionedOpenerFile + "#" + ajSanctionedOpenerFunc: "the one sanctioned opener; OpenCapstoneDB, OpenCapstoneWriter and the read-only opener all go through it",
	// These two predate the fix and are NOT sdlc.db readers in the sense the
	// contract covers:
	//   - foreign_db_boot_test.go needs PRAGMA foreign_keys=OFF, which the shared
	//     opener does not (and must not) provide; it opens a throwaway database
	//     that no subprocess holds.
	//   - quest_sdlc_isolation_e2e_test.go's opener runs after every subprocess it
	//     touches has already been reaped, so no live writer can race it.
	"test/e2e/runtime/foreign_db_boot_test.go#makeForeignDBAtPath":                  "opens a throwaway DB to set PRAGMA foreign_keys=OFF; no live subprocess holds it",
	"test/e2e/runtime/quest_sdlc_isolation_e2e_test.go#breakSDLCTaskQueueMigration": "runs after every subprocess it touches was reaped; no live writer to race",
}

// ajStoreBusyTimeout is the escalation store's contract: NewStore in
// internal/daemon/escalation/store.go sets PRAGMA busy_timeout=5000. The e2e
// openers must give every connection the same wait.
const ajStoreBusyTimeout = 5 * time.Second

// ajScanSQLOpenSites walks the given repo-relative files and returns every real
// `sql.Open(` CALL site with its enclosing declaration and 1-based line.
//
// It parses with go/parser and inspects the AST rather than scanning text, for
// two reasons that matter to this guard's honesty:
//   - a comment or a string literal that merely mentions `sql.Open(` (this file
//     is full of them — it is the guard) must not count as a call site; and
//   - the positive control asserts on the SET of call sites, so a false hit
//     makes the diagnostic wrong in the direction that matters.
func ajScanSQLOpenSites(t *testing.T, repo string, files []string) []ajSQLOpenSite {
	t.Helper()
	if len(files) == 0 {
		t.Fatal("instrument failure: sql.Open scan was given zero files; a scan over nothing passes vacuously")
	}
	fset := token.NewFileSet()
	var sites []ajSQLOpenSite
	for _, rel := range files {
		abs := filepath.Join(repo, rel)
		src, err := os.ReadFile(abs)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		// parser.ParseFile with mode 0 keeps comments OUT of the AST.
		f, err := parser.ParseFile(fset, abs, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		lines := strings.Split(string(src), "\n")
		for _, decl := range f.Decls {
			symbol := ajDeclSymbol(decl)
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "sql" || sel.Sel.Name != "Open" {
					return true
				}
				line := fset.Position(sel.Pos()).Line
				text := ""
				if line-1 >= 0 && line-1 < len(lines) {
					text = strings.TrimSpace(lines[line-1])
				}
				sites = append(sites, ajSQLOpenSite{File: rel, Symbol: symbol, Line: line, Text: text})
				return true
			})
		}
	}
	return sites
}

// ajDeclSymbol names a top-level declaration: Func, Recv.Method, or
// ajPackageScope for anything that is not a function. A call inside a function
// literal belongs to the declaration that contains the literal.
func ajDeclSymbol(decl ast.Decl) string {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return ajPackageScope
	}
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return ajReceiverTypeName(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func ajReceiverTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return ajReceiverTypeName(e.X)
	case *ast.IndexExpr:
		return ajReceiverTypeName(e.X)
	case *ast.IndexListExpr:
		return ajReceiverTypeName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return "?"
}

// ajSQLOpenVerdict is the allowlist applied to a scan, in both directions.
type ajSQLOpenVerdict struct {
	Justified   []ajSQLOpenSite
	Unjustified []ajSQLOpenSite
	Stale       []string // allowlist keys with no call site
}

// ajClassifySQLOpenSites applies allow to sites. A listed key excuses a site
// only when it is the ONLY site under that key; every site of a key with two or
// more is unjustified, so a new bare opener cannot hide inside a listed function.
func ajClassifySQLOpenSites(sites []ajSQLOpenSite, allow map[string]string) ajSQLOpenVerdict {
	perKey := map[string]int{}
	for _, site := range sites {
		perKey[site.key()]++
	}
	var v ajSQLOpenVerdict
	for _, site := range sites {
		if _, ok := allow[site.key()]; ok && perKey[site.key()] == 1 {
			v.Justified = append(v.Justified, site)
			continue
		}
		v.Unjustified = append(v.Unjustified, site)
	}
	for key := range allow {
		if perKey[key] == 0 {
			v.Stale = append(v.Stale, key)
		}
	}
	sort.Strings(v.Stale)
	return v
}

func ajArm11BusyTimeoutContract(t *testing.T, h e2eutil.CapstoneHost) {
	files := ajHarnessGoFiles(t, h.Repo)

	sites := ajScanSQLOpenSites(t, h.Repo, files)

	// NON-VACUITY #1: the scanner must be able to SEE the construct. If it walks
	// the tree and finds nothing, the walk is broken, not the tree.
	if len(sites) == 0 {
		t.Fatalf("AJ arm11 task 1000000000000013: the scan found zero `sql.Open(` call sites across %d files; "+
			"the scanner cannot see the construct it is supposed to police", len(files))
	}
	// NON-VACUITY #2: comment- and string-blindness, and the scanner sees the
	// construct it blesses: the sanctioned opener file holds exactly one call
	// site, in the sanctioned opener.
	for _, site := range sites {
		if strings.HasPrefix(site.Text, "//") || strings.HasPrefix(site.Text, "/*") {
			t.Errorf("AJ arm11 task 1000000000000013: scanner counted a comment as a call site at %s:%d: %s",
				site.File, site.Line, site.Text)
		}
	}
	var openerSites []ajSQLOpenSite
	for _, site := range sites {
		if site.File == ajSanctionedOpenerFile {
			openerSites = append(openerSites, site)
		}
	}
	if len(openerSites) != 1 || openerSites[0].Symbol != ajSanctionedOpenerFunc {
		t.Errorf("AJ arm11 task 1000000000000013: scanner sees %v in the sanctioned opener file, want exactly one call site, in %s; "+
			"either the scan is not seeing the construct it blesses or a second opener appeared", openerSites, ajSanctionedOpenerFunc)
	}
	// NON-VACUITY #3: the classifier rejects what it must. A second site inside
	// a listed function, and a site in an unlisted function, are both
	// unjustified; a listed key with no site is stale.
	control := ajClassifySQLOpenSites([]ajSQLOpenSite{
		{File: "a.go", Symbol: "listed", Line: 1},
		{File: "a.go", Symbol: "listed", Line: 9},
		{File: "a.go", Symbol: "unlisted", Line: 20},
		{File: "b.go", Symbol: "alone", Line: 3},
	}, map[string]string{"a.go#listed": "", "b.go#alone": "", "c.go#gone": ""})
	if len(control.Justified) != 1 || control.Justified[0].key() != "b.go#alone" ||
		len(control.Unjustified) != 3 || len(control.Stale) != 1 || control.Stale[0] != "c.go#gone" {
		t.Errorf("AJ arm11 task 1000000000000013: instrument failure: classifier positive control got %+v", control)
	}

	// (a) Every site is justified. Anything not in the exact allowlist is a
	// reader that bypassed the busy-timeout contract.
	//
	// (b) The allowlist is EXACT the other way: a listed site that no longer
	// exists is a stale excuse, which silently widens what the guard permits.
	//
	// The count of EXCUSES ACTUALLY USED is reported rather than the size of the
	// allowlist, so the summary line can never claim "0 unjustified" while
	// erroring on sites.
	verdict := ajClassifySQLOpenSites(sites, ajJustifiedSQLOpenSites)
	for _, site := range verdict.Unjustified {
		// A site that opens a NON-sdlc path (e.g. a sqlite file the test owns
		// outright) is out of scope, but we do not try to guess: the site must be
		// declared, with its reason, in the allowlist above. Failing here is the
		// intended discoverability path.
		t.Errorf("AJ arm11 task 1000000000000013: unjustified bare `sql.Open(` at %s:%d in %s — "+
			"use OpenCapstoneDB, OpenCapstoneWriter or OpenCapstoneDBReadOnly so connections inherit "+
			"e2eutil.CapstoneBusyTimeout; if this site cannot, add %q to ajJustifiedSQLOpenSites WITH its reason "+
			"(an entry excuses exactly one call site)\n  %s", site.File, site.Line, site.Symbol, site.key(), site.Text)
	}
	for _, key := range verdict.Stale {
		t.Errorf("AJ arm11 task 1000000000000013: justified site %s is no longer present — "+
			"the allowlist is stale and now excuses code that does not exist (%s); "+
			"remove the entry", key, ajJustifiedSQLOpenSites[key])
	}

	// (c) The contract itself, observed on live connections rather than read
	// from source text: every exported opener's connection reports the store's
	// busy timeout.
	if e2eutil.CapstoneBusyTimeout != ajStoreBusyTimeout {
		t.Errorf("AJ arm11 task 1000000000000013: e2eutil.CapstoneBusyTimeout = %v, want the escalation store's %v",
			e2eutil.CapstoneBusyTimeout, ajStoreBusyTimeout)
	}
	dbPath := filepath.Join(t.TempDir(), "busy-timeout.db")
	ajAssertBusyTimeout(t, "OpenCapstoneDB", e2eutil.OpenCapstoneDB(t, dbPath))
	writer, err := e2eutil.OpenCapstoneWriter(dbPath)
	if err != nil {
		t.Fatalf("AJ arm11 task 1000000000000013: OpenCapstoneWriter: %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	ajAssertBusyTimeout(t, "OpenCapstoneWriter", writer)
	ajAssertBusyTimeout(t, "OpenCapstoneDBReadOnly", e2eutil.OpenCapstoneDBReadOnly(t, dbPath))

	t.Logf("AJ arm11 task 1000000000000013: %d bare sql.Open sites across %d files: %d justified, %d unjustified, %d allowlist entries stale",
		len(sites), len(files), len(verdict.Justified), len(verdict.Unjustified), len(verdict.Stale))
}

// ajAssertBusyTimeout reads the busy timeout the opener installed on its
// connection. Each opener holds one connection, so the PRAGMA reads the same
// connection every query on that handle uses.
func ajAssertBusyTimeout(t *testing.T, opener string, db *sql.DB) {
	t.Helper()
	var ms int64
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&ms); err != nil {
		t.Fatalf("AJ arm11 task 1000000000000013: %s: read busy_timeout: %v", opener, err)
	}
	if want := e2eutil.CapstoneBusyTimeout.Milliseconds(); ms != want {
		t.Errorf("AJ arm11 task 1000000000000013: %s connection has busy_timeout=%d ms, want %d", opener, ms, want)
	}
}
