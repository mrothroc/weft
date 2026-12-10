// Command lint-test-history fails when a test depends on the repository's own
// Git history: a git call that names a fixed commit, or a skip taken when that
// history is missing. A clone of the published repository has a single root,
// so such a test either fails or silently stops covering what it was for.
// Repository content a test needs from an old revision belongs in testdata,
// with its provenance.
//
// It also rejects skips that tell the reader to build or stage the bundled
// plugin. A missing required build artifact must fail the test.
//
// Scope: tracked Go files that are tests (*_test.go) or test support (under
// test/ or any testutil/ directory). testdata/ and vendor/ are not scanned.
package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// historySubcommands read objects by name, so a fixed commit argument means
// the test needs that commit to exist in the clone.
var historySubcommands = map[string]bool{
	"archive": true, "show": true, "cat-file": true, "rev-parse": true, "rev-list": true, "log": true,
	"ls-tree": true, "merge-base": true, "diff": true, "checkout": true, "describe": true,
	"reset": true, "switch": true, "cherry-pick": true, "rebase": true, "branch": true, "tag": true, "update-ref": true,
}

var (
	objectName      = regexp.MustCompile(`(?i)^[0-9a-f]{7,40}$`)
	ancestrySuffix  = regexp.MustCompile(`([~^][0-9]*)+$`)
	historySkip     = regexp.MustCompile(`(?i)(git history|history unavailable|unavailable in (local )?git history|revision\b.*\bunavailable|commit\b.*\bunavailable)`)
	bundledSkip     = regexp.MustCompile(`(?i)(make[[:space:]]+build|stage-bundled)`)
	revisionDivider = regexp.MustCompile(`\.\.\.?`)
)

// namesFixedCommit reports whether a revision argument names a literal object:
// either side of a range (A..B, A...B), with an optional ^ exclusion prefix,
// ~N/^N ancestry, a ^{type} peel or a :path suffix. Object names are hex in either case.
func namesFixedCommit(s string) bool {
	for _, side := range revisionDivider.Split(s, -1) {
		side = strings.TrimPrefix(side, "^")
		if i := strings.IndexByte(side, ':'); i >= 0 {
			side = side[:i]
		}
		if i := strings.Index(side, "^{"); i >= 0 && strings.HasSuffix(side, "}") {
			side = side[:i]
		}
		if objectName.MatchString(ancestrySuffix.ReplaceAllString(side, "")) {
			return true
		}
	}
	return false
}

type finding struct {
	path string
	line int
	text string
}

func main() {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-test-history:", err)
		os.Exit(2)
	}
	files, err := trackedFiles(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-test-history:", err)
		os.Exit(2)
	}
	findings, scanned, err := scan(root, files)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-test-history:", err)
		os.Exit(2)
	}
	if len(findings) == 0 {
		fmt.Printf("lint-test-history: OK (scanned %d test files for history dependencies and bundled build skips)\n", scanned)
		return
	}
	fmt.Printf("lint-test-history: %d finding(s):\n", len(findings))
	for _, f := range findings {
		fmt.Printf("  %s:%d  %s\n", f.path, f.line, f.text)
	}
	fmt.Println("\nKeep any required old revision content under testdata with its provenance. For missing bundled build artifacts, fail the test with the expected path and build command.")
	os.Exit(1)
}

func repoRoot() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("find repository root: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func trackedFiles(root string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.go")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list tracked files: %w", err)
	}
	var files []string
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files, nil
}

// inScope reports whether a repository-relative path is test code or test support.
func inScope(path string) bool {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for _, part := range parts[:len(parts)-1] {
		if part == "testdata" || part == "vendor" {
			return false
		}
	}
	if strings.HasSuffix(path, "_test.go") || parts[0] == "test" {
		return true
	}
	for _, part := range parts[:len(parts)-1] {
		if part == "testutil" {
			return true
		}
	}
	return false
}

// scan parses every in-scope file. Each package (a directory and package name)
// is type-checked so an identifier resolves to the constant its scope declares,
// never to a same-named constant elsewhere in the package.
func scan(root string, files []string) ([]finding, int, error) {
	byDir := map[string][]string{}
	for _, f := range files {
		if inScope(f) {
			byDir[filepath.Dir(f)] = append(byDir[filepath.Dir(f)], f)
		}
	}
	var findings []finding
	scanned := 0
	for _, group := range byDir {
		fset := token.NewFileSet()
		byPackage := map[string][]*ast.File{}
		rels := map[*ast.File]string{}
		for _, rel := range group {
			file, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, 0, fmt.Errorf("parse %s: %w", rel, err)
			}
			byPackage[file.Name.Name] = append(byPackage[file.Name.Name], file)
			rels[file] = rel
		}
		for name, pkgFiles := range byPackage {
			info := resolveConstants(fset, name, pkgFiles)
			for _, file := range pkgFiles {
				scanned++
				findings = append(findings, check(fset, rels[file], file, info)...)
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].path != findings[j].path {
			return findings[i].path < findings[j].path
		}
		return findings[i].line < findings[j].line
	})
	return findings, scanned, nil
}

// errNoImports keeps the checker local: imported packages stay unresolved, so a
// constant built from one is not resolved, while every identifier declared in
// the package still binds to its own scope.
var errNoImports = errors.New("lint-test-history does not load imports")

type noImporter struct{}

func (noImporter) Import(string) (*types.Package, error) { return nil, errNoImports }

// resolveConstants type-checks one package's files for identifier bindings.
// Type errors are expected (imports are not loaded) and do not stop the check.
func resolveConstants(fset *token.FileSet, name string, files []*ast.File) *types.Info {
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: noImporter{}, Error: func(error) {}}
	_, _ = conf.Check(name, fset, files, info)
	return info
}

// stringValue resolves a string literal, a constant in scope, or a +
// concatenation of them.
func stringValue(expr ast.Expr, info *types.Info) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		c, ok := info.Uses[e].(*types.Const)
		if !ok || c.Val().Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(c.Val()), true
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := stringValue(e.X, info)
		if !ok {
			return "", false
		}
		right, ok := stringValue(e.Y, info)
		if !ok {
			// A fixed commit joined with a runtime path still names that commit.
			return left, true
		}
		return left + right, true
	case *ast.ParenExpr:
		return stringValue(e.X, info)
	}
	return "", false
}

func check(fset *token.FileSet, rel string, file *ast.File, info *types.Info) []finding {
	var out []finding
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := calleeName(call.Fun)
		if name == "Skip" || name == "Skipf" || name == "SkipNow" {
			if len(call.Args) > 0 {
				if msg, ok := stringValue(call.Args[0], info); ok && historySkip.MatchString(msg) {
					out = append(out, finding{rel, fset.Position(call.Pos()).Line, "test skips when repository history is missing: " + strconv.Quote(msg)})
				}
			}
			for _, arg := range call.Args {
				if msg, ok := stringValue(arg, info); ok && bundledSkip.MatchString(msg) {
					out = append(out, finding{rel, fset.Position(call.Pos()).Line, "test skips on a bundled build prerequisite: " + strconv.Quote(msg)})
					break
				}
			}
			return true
		}
		gitCall := strings.Contains(strings.ToLower(name), "git")
		subcommand, commit := "", ""
		for _, arg := range call.Args {
			s, ok := stringValue(arg, info)
			if !ok {
				continue
			}
			switch {
			case s == "git" || strings.HasSuffix(s, "/git"):
				gitCall = true
			case historySubcommands[s] && subcommand == "":
				subcommand = s
			case namesFixedCommit(s) && commit == "":
				commit = s
			}
		}
		if gitCall && subcommand != "" && commit != "" {
			out = append(out, finding{rel, fset.Position(call.Pos()).Line, fmt.Sprintf("git %s names a fixed commit %s", subcommand, strconv.Quote(commit))})
		}
		return true
	})
	return out
}

func calleeName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}
