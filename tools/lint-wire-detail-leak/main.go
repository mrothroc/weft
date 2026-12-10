// Command lint-wire-detail-leak fails when transport/infra wire detail leaks
// into domain or config layers. It enforces two boundary rules established by
// the R4 "stop wire-protocol/infra details bleeding" work:
//
//  1. HTTP_* artifacts (raw HTTP status strings like "HTTP_404", or
//     fmt.Sprintf("HTTP_%d", …)) may appear ONLY inside the sanctioned HTTP
//     transport packages. Domain-layer code must speak the semantic protocol
//     error codes (core/plugin/transport.ProtocolCode*), never raw HTTP
//     status strings. The HTTP transport is the one place a raw status is
//     translated into a semantic code.
//
//  2. The stdio executor must spawn ExecutorConfig.BinaryPath, never treat
//     ExecutorConfig.Model (an AI model name) as a binary path. A new
//     `cfg.Model` read inside internal/executor/stdio that feeds a process
//     spawn is rejected; the deprecated compat shim in executor.go carries an
//     explicit escape token.
//
// What this guard does NOT check
//
//   - Test files (_test.go) and generated files (*.gen.go / *_generated.go).
//   - vendor/, node_modules/, hidden dirs, and the tools/ directory itself.
//   - Lines carrying the escape token "weft:allow-wire-detail" (used for the
//     one deprecated stdio Model-as-binary compat shim and the HTTP transport
//     fallback itself).
//
// Self-tests: tools/lint-wire-detail-leak/main_test.go (Makefile target
// lint-wire-detail-leak-selftest), following the convention of the other lint
// guards.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// allowToken suppresses a finding on the same source line.
const allowToken = "weft:allow-wire-detail"

// httpTransportDirs are the package directories permitted to mention HTTP_*
// wire artifacts: they ARE the HTTP transport, so translating raw status into
// a semantic code (and the HTTP_%d fallback for unmapped statuses) is their
// job. Paths are repo-root-relative prefixes.
var httpTransportDirs = []string{
	"internal/plugin",       // HTTPTransport + SSE: status → semantic code
	"core/plugin/transport", // canonical code constants + doc references
}

// stdioDir is the package whose factory must not treat Model as a binary path.
const stdioDir = "internal/executor/stdio"

type finding struct {
	file string
	line int
	rule string
	msg  string
}

func main() {
	// Always scan the current tree from the repo root (the Makefile invokes
	// this with no arguments). Avoiding an os.Args-derived root keeps the path
	// untainted for gosec's G703 path-traversal analysis, matching the other
	// lint guards. The selftest exercises scanFile directly.
	var findings []finding
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "node_modules" || name == "tools" ||
				(strings.HasPrefix(name, ".") && name != "." && name != "..") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") ||
			strings.HasSuffix(path, ".gen.go") ||
			strings.HasSuffix(path, "_generated.go") {
			return nil
		}
		fs, err := scanFile(path)
		if err != nil {
			return err
		}
		findings = append(findings, fs...)
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "lint-wire-detail-leak: walk error: %v\n", err)
		os.Exit(2)
	}

	if len(findings) > 0 {
		fmt.Fprintln(os.Stderr, "lint-wire-detail-leak: wire/infra detail leaked into a domain/config layer:")
		for _, f := range findings {
			fmt.Fprintf(os.Stderr, "  %s:%d [%s] %s\n", f.file, f.line, f.rule, f.msg)
		}
		os.Exit(1)
	}
}

func relSlash(path string) string {
	return filepath.ToSlash(filepath.Clean(path))
}

func inHTTPTransport(path string) bool {
	p := relSlash(path)
	for _, dir := range httpTransportDirs {
		if strings.Contains(p, dir+"/") {
			return true
		}
	}
	return false
}

func inStdio(path string) bool {
	return strings.Contains(relSlash(path), stdioDir+"/")
}

func scanFile(path string) ([]finding, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		// A non-parseable file is not this guard's concern.
		return nil, nil
	}
	lines := strings.Split(string(src), "\n")
	lineHasToken := func(n int) bool {
		if n-1 < 0 || n-1 >= len(lines) {
			return false
		}
		return strings.Contains(lines[n-1], allowToken)
	}

	var out []finding
	httpAllowed := inHTTPTransport(path)
	stdio := inStdio(path)

	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(x.Value)
			if err != nil {
				return true
			}
			if strings.Contains(val, "HTTP_") && !httpAllowed {
				ln := fset.Position(x.Pos()).Line
				if lineHasToken(ln) {
					return true
				}
				out = append(out, finding{
					file: path, line: ln, rule: "http-artifact",
					msg: fmt.Sprintf("HTTP_* wire artifact %q outside an HTTP transport package; use a semantic transport.ProtocolCode* instead", val),
				})
			}
		case *ast.SelectorExpr:
			// In the stdio package, reject reading cfg.Model (the AI model
			// name) — the factory must spawn BinaryPath. The deprecated compat
			// shim carries the escape token.
			if stdio && x.Sel != nil && x.Sel.Name == "Model" {
				ln := fset.Position(x.Pos()).Line
				if lineHasToken(ln) {
					return true
				}
				out = append(out, finding{
					file: path, line: ln, rule: "model-as-binary",
					msg: "stdio executor reads .Model (an AI model name); spawn ExecutorConfig.BinaryPath instead",
				})
			}
		}
		return true
	})
	return out, nil
}
