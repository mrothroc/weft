package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// leaseTokenKey reports whether a structured-log key literally names a lease
// token. A key is "whole" when its lowercased spelling is exactly one of the
// known token field names, so unrelated keys that merely mention a token (for
// example "token_bucket") are not swept in.
func leaseTokenKey(key string) bool {
	switch strings.ToLower(key) {
	case "token", "leasetoken", "lease_token":
		return true
	}
	return false
}

// tokenSelectorName reports whether an identifier is one of the lease-token
// fields on executor.LeaseRef / executor.TaskLease.
func tokenSelectorName(name string) bool {
	return name == "Token" || name == "LeaseToken"
}

// logCallSkip describes a detected log/print call and how many leading
// arguments are message/format/writer rather than structured key/value pairs.
type logCallSkip int

func classifyLogCall(call *ast.CallExpr) (skip logCallSkip, ok bool) {
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel {
		return 0, false
	}
	name := sel.Sel.Name
	if id, isIdent := sel.X.(*ast.Ident); isIdent {
		switch id.Name {
		case "slog":
			if skip, ok := slogMessageSkip(name); ok {
				return skip, true
			}
		case "log":
			switch name {
			case "Print", "Printf", "Println", "Fatal", "Fatalf", "Fatalln", "Panic", "Panicf", "Panicln", "Output":
				return 1, true
			}
		case "fmt":
			if len(call.Args) == 0 || !isOSStderr(call.Args[0]) {
				return 0, false
			}
			switch name {
			case "Fprintf":
				return 2, true
			case "Fprint", "Fprintln":
				return 1, true
			}
		}
	}
	// A method call on a logger value: logger.Info(...), w.log.Error(...).
	return slogMessageSkip(name)
}

// slogMessageSkip counts the leading context, level and message arguments of a
// slog function or Logger method; key/value pairs follow them.
func slogMessageSkip(name string) (logCallSkip, bool) {
	switch name {
	case "Debug", "Info", "Warn", "Error":
		return 1, true
	case "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
		return 2, true
	case "Log", "LogAttrs":
		return 3, true
	}
	return 0, false
}

// containsTokenAttr reports whether an argument builds a slog attribute whose
// key names a lease token: slog.String("token", v), slog.Any(...), or a
// slog.Attr{Key: "token"} literal.
func containsTokenAttr(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && len(node.Args) > 0 {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "slog" {
					if key, ok := unquotedString(node.Args[0]); ok && leaseTokenKey(key) {
						found = true
					}
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := node.Key.(*ast.Ident); ok && id.Name == "Key" {
				if key, ok := unquotedString(node.Value); ok && leaseTokenKey(key) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func isOSStderr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "os" && sel.Sel.Name == "Stderr"
}

// containsTokenSelector reports whether any selector expression in the tree
// ends in .Token or .LeaseToken. It covers a direct argument as well as a token
// threaded through fmt.Sprintf/Sprint* and string concatenation.
func containsTokenSelector(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && tokenSelectorName(sel.Sel.Name) {
			found = true
			return false
		}
		return true
	})
	return found
}

func unquotedString(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// leaseTokenLogLeak is one offending call site.
type leaseTokenLogLeak struct {
	position token.Position
	reason   string
}

func scanLeaseTokenLogFile(fset *token.FileSet, path string, src []byte) ([]leaseTokenLogLeak, error) {
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	var leaks []leaseTokenLogLeak
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		skip, isLog := classifyLogCall(call)
		if !isLog {
			return true
		}
		for i, arg := range call.Args {
			if i >= int(skip) {
				if key, ok := unquotedString(arg); ok && leaseTokenKey(key) {
					leaks = append(leaks, leaseTokenLogLeak{
						position: fset.Position(call.Pos()),
						reason:   "structured key " + strconv.Quote(key) + " names a lease token",
					})
				}
			}
			if i >= int(skip) && containsTokenAttr(arg) {
				leaks = append(leaks, leaseTokenLogLeak{
					position: fset.Position(call.Pos()),
					reason:   "slog attribute key names a lease token",
				})
			}
			if containsTokenSelector(arg) {
				leaks = append(leaks, leaseTokenLogLeak{
					position: fset.Position(call.Pos()),
					reason:   "argument renders a .Token/.LeaseToken selector",
				})
			}
		}
		return true
	})
	return leaks, nil
}

// TestLeaseTokenNeverReachesLogs is the executable guard: no non-test slog/log
// call under the core module or internal/daemon may emit a lease token,
// whether as a structured key, a selector, or interpolation into a message.
func TestLeaseTokenNeverReachesLogs(t *testing.T) {
	roots := []string{"."}
	daemonRoot := filepath.Join("..", "internal", "daemon")
	if _, err := os.Stat(daemonRoot); err != nil {
		t.Logf("guard skipped %s (source absent under GOWORK=off or a split module): %v", daemonRoot, err)
	} else {
		roots = append(roots, daemonRoot)
	}

	fset := token.NewFileSet()
	var leaks []leaseTokenLogLeak
	for _, root := range roots {
		// Scan through a root-scoped handle so a symlink cannot steer a read
		// outside the tree being guarded.
		scoped, err := os.OpenRoot(root)
		if err != nil {
			t.Fatalf("open %s: %v", root, err)
		}
		err = fs.WalkDir(scoped.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				name := entry.Name()
				if rel != "." && (name == "testdata" || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			src, err := scoped.ReadFile(rel)
			if err != nil {
				return err
			}
			found, err := scanLeaseTokenLogFile(fset, filepath.Join(root, filepath.FromSlash(rel)), src)
			if err != nil {
				return err
			}
			leaks = append(leaks, found...)
			return nil
		})
		if closeErr := scoped.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatalf("scanning %s: %v", root, err)
		}
	}

	for _, leak := range leaks {
		t.Errorf("%s: %s", leak.position, leak.reason)
	}
}

// TestLeaseTokenGuardDetectsCallForms pins the call forms the guard must see,
// so a narrowed classifier fails here rather than going quietly blind.
func TestLeaseTokenGuardDetectsCallForms(t *testing.T) {
	for name, body := range map[string]string{
		"context_method":  `slog.WarnContext(ctx, "msg", "token", v)`,
		"logger_context":  `logger.ErrorContext(ctx, "msg", "lease_token", v)`,
		"log_attrs":       `slog.LogAttrs(ctx, slog.LevelWarn, "msg", slog.String("token", v))`,
		"attr_helper":     `slog.Warn("msg", slog.String("token", v))`,
		"attr_any":        `logger.Info("msg", slog.Any("LeaseToken", v))`,
		"attr_literal":    `slog.Warn("msg", slog.Attr{Key: "token", Value: slog.StringValue(v)})`,
		"context_message": `slog.InfoContext(ctx, fmt.Sprintf("lease %s", ref.Token))`,
	} {
		t.Run(name, func(t *testing.T) {
			src := "package p\nfunc f() {\n\t" + body + "\n}\n"
			leaks, err := scanLeaseTokenLogFile(token.NewFileSet(), name+".go", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			if len(leaks) == 0 {
				t.Fatalf("guard missed %s", body)
			}
		})
	}
	// A non-secret key in the message position, and a key that only mentions a
	// token, must stay clean.
	for _, body := range []string{
		`slog.WarnContext(ctx, "token", "task_id", v)`,
		`slog.Warn("msg", slog.String("token_bucket", v))`,
	} {
		src := "package p\nfunc f() {\n\t" + body + "\n}\n"
		leaks, err := scanLeaseTokenLogFile(token.NewFileSet(), "clean.go", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(leaks) != 0 {
			t.Fatalf("guard flagged a clean call %s: %+v", body, leaks)
		}
	}
}
