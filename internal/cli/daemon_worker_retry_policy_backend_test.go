package cli

import (
	"context"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// assertFileHasNoImportPrefix fails if the given source file (relative to the
// package dir) imports any path with the given prefix.
func assertFileHasNoImportPrefix(t *testing.T, file, prefix string) {
	t.Helper()
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, imp := range af.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatalf("unquote import in %s: %v", file, err)
		}
		if strings.HasPrefix(path, prefix) {
			pos := fset.Position(imp.Pos())
			t.Errorf("%s:%d imports %q (forbidden prefix %q): retry classification must route over the daemon.* protocol, not via an in-process SDLC import",
				pos.Filename, pos.Line, path, prefix)
		}
	}
}

type errorDaemonRouter struct{}

func (errorDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, context.DeadlineExceeded
}
