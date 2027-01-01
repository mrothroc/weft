package verification

import (
	"cmp"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"wefthq.dev/weft/core/result"
)

// RejectionDiagnostic is only for evaluated rejections. In particular, a base
// timeout supersedes candidate findings, and TimeoutSummary can contain argv.
func (e Evaluation) RejectionDiagnostic() string {
	if e.TimeoutSummary != "" {
		return "verification timed out"
	}
	if e.diagnostic != "" {
		return e.diagnostic
	}
	return "verification rejected, details unavailable"
}

func environmentDiagnostic(kind string) string {
	switch kind {
	case moduleOutsideWorkspaceKind, unresolvedKind, replacementKind, cacheMissingKind:
		return kind
	case "verification_cache":
		return "verification cache unavailable"
	default:
		return "verification prerequisite failed"
	}
}

// No assertion details or subtest names cross this boundary. Even a syntactically
// valid Go summary can be printed by a test, so corroborate names in the checkout.
type failureLabel struct{ pkg, kind, test string }

func reportDiagnostic(ctx context.Context, dir string, pkgs, env []string, labels []failureLabel) string {
	slices.SortFunc(labels, func(a, b failureLabel) int {
		return cmp.Or(strings.Compare(a.pkg, b.pkg), strings.Compare(a.kind, b.kind), strings.Compare(a.test, b.test))
	})
	root, err := os.OpenRoot(dir)
	if err != nil {
		return labels[0].kind
	}
	defer func() { _ = root.Close() }()
	names := publicNames{root: root, selected: pkgs, env: append(os.Environ(), env...), remaining: 4 << 20}
	members := newSelectionModules(dir)
	if members.loadWork() {
		names.addModule(".")
		for _, use := range slices.Sorted(maps.Keys(members.uses)) {
			if ctx.Err() != nil || names.remaining <= 0 {
				break
			}
			if use != "." {
				names.addModule(use)
			}
		}
	}
	var text strings.Builder
	var last, pkg, folder string
	var tests map[string]bool
	for _, label := range slices.Compact(labels) {
		if ctx.Err() != nil {
			break
		}
		if label.pkg != pkg {
			pkg = label.pkg
			folder = names.packageDir(pkg)
			tests = nil
		}
		entry := label.kind
		if folder != "" {
			entry += " in " + pkg
			if label.test != "" && names.safe(label.test) {
				if tests == nil {
					tests = names.testNames(ctx, folder)
				}
				if tests[label.test] {
					entry += " " + label.test
				}
			}
		}
		if last == entry {
			continue
		}
		if text.Len() > 0 {
			text.WriteString(", ")
		}
		text.WriteString(entry)
		if text.Len() > result.MaxDiagnosticBytes {
			break
		}
		last = entry
	}
	return boundedText(text.String(), result.MaxDiagnosticBytes)
}

type publicNames struct {
	root          *os.Root
	selected, env []string
	modules       map[string]string
	remaining     int64
}

// Only inspect regular files, with a shared read budget across failing packages.
func (n *publicNames) read(file string) []byte {
	info, err := n.root.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > n.remaining {
		return nil
	}
	f, err := n.root.Open(file)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, n.remaining+1))
	n.remaining -= int64(len(data))
	if err != nil || n.remaining < 0 {
		return nil
	}
	return data
}

func (n *publicNames) addModule(dir string) {
	name := modfile.ModulePath(n.read(path.Join(dir, "go.mod")))
	if name == "" {
		return
	}
	if n.modules == nil {
		n.modules = map[string]string{}
	}
	if _, exists := n.modules[name]; exists {
		dir = ""
	}
	n.modules[name] = dir
}

var credentialLabel = regexp.MustCompile(`(?i)(gh[pousr]_|github_pat_|sk-|AKIA[0-9A-Z]{16}|xox[baprs]-|eyJ[A-Za-z0-9_-]{10,}\.)`)

func (n *publicNames) safe(s string) bool {
	if len(s) > 4096 || credentialLabel.MatchString(s) {
		return false
	}
	// Compare whole labels and path elements even for short values. For
	// embedded values, ignore common one-character flags and tiny counters.
	parts := strings.Split(s, "/")
	for _, entry := range n.env {
		_, v, _ := strings.Cut(entry, "=")
		if v != "" && ((len(v) >= 4 && strings.Contains(s, v)) || slices.Contains(parts, v) || s == v) {
			return false
		}
	}
	return true
}

func (n *publicNames) packageDir(pkg string) string {
	if !n.safe(pkg) {
		return ""
	}
	if strings.HasPrefix(pkg, "./") && slices.Contains(n.selected, pkg) && module.CheckImportPath(pkg[2:]) == nil {
		return pkg[2:]
	}
	if module.CheckImportPath(pkg) != nil {
		return ""
	}
	var prefix, folder string
	for name, dir := range n.modules {
		if len(name) > len(prefix) && (pkg == name || strings.HasPrefix(pkg, name+"/")) {
			prefix, folder = name, dir
		}
	}
	if folder == "" {
		return ""
	}
	dir := path.Join(folder, strings.TrimPrefix(pkg[len(prefix):], "/"))
	if !isFullSuiteSentinel(n.selected) && !slices.Contains(n.selected, packageArg(dir)) {
		return ""
	}
	if info, err := n.root.Lstat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

func (n *publicNames) testNames(ctx context.Context, dir string) map[string]bool {
	tests := map[string]bool{}
	d, err := n.root.Open(dir)
	if err != nil {
		return tests
	}
	defer func() { _ = d.Close() }()
	files, err := d.ReadDir(4097)
	if err != nil || len(files) > 4096 {
		return tests
	}
	slices.SortFunc(files, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, f := range files {
		if ctx.Err() != nil || n.remaining <= 0 {
			break
		}
		if !strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		data := n.read(path.Join(dir, f.Name()))
		if data == nil {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f.Name(), data, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				tests[fn.Name.Name] = true
			}
		}
	}
	return tests
}
