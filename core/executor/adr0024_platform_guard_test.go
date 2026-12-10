package executor

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// The off-platform collector cannot run on a supported host, and a skipped
// test proves nothing. This guard reads the two platform files as source on
// every host instead, so ADR 0024's clause is checked wherever the suite runs:
// collection exists on Linux and Darwin only, every other platform compiles
// the refusing stub, and that stub names ARTIFACT_PLATFORM_UNSUPPORTED.
// artifact_files_other_test.go asserts the same behaviour where it compiles.

const (
	adr0024CollectorSource = "artifact_files_unix.go"
	adr0024StubSource      = "artifact_files_other.go"
)

func adr0024Parse(t *testing.T, name string) (*ast.File, constraint.Expr) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if constraint.IsGoBuild(comment.Text) {
				expr, err := constraint.Parse(comment.Text)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return file, expr
			}
		}
	}
	t.Fatalf("%s carries no //go:build constraint", name)
	return nil, nil
}

func adr0024BoolConst(t *testing.T, file *ast.File, name string) string {
	t.Helper()
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if ident.Name == name && i < len(value.Values) {
					if lit, ok := value.Values[i].(*ast.Ident); ok {
						return lit.Name
					}
				}
			}
		}
	}
	t.Fatalf("constant %s not declared as a boolean literal", name)
	return ""
}

func TestADR0024CollectionIsLinuxDarwinOnly(t *testing.T) {
	collector, collectorBuild := adr0024Parse(t, adr0024CollectorSource)
	stub, stubBuild := adr0024Parse(t, adr0024StubSource)
	for goos, supported := range map[string]bool{
		"linux": true, "darwin": true,
		"windows": false, "freebsd": false, "openbsd": false, "netbsd": false, "dragonfly": false,
		"solaris": false, "illumos": false, "aix": false, "plan9": false, "js": false, "wasip1": false,
	} {
		tags := func(tag string) bool { return tag == goos }
		if got := collectorBuild.Eval(tags); got != supported {
			t.Errorf("GOOS=%s: %s compiled=%t, want %t", goos, adr0024CollectorSource, got, supported)
		}
		if got := stubBuild.Eval(tags); got == supported {
			t.Errorf("GOOS=%s: %s compiled=%t, want %t (exactly one implementation per platform)", goos, adr0024StubSource, got, !supported)
		}
	}
	if got := adr0024BoolConst(t, collector, "ArtifactPlatformSupported"); got != "true" {
		t.Errorf("%s: ArtifactPlatformSupported=%s, want true", adr0024CollectorSource, got)
	}
	if got := adr0024BoolConst(t, stub, "ArtifactPlatformSupported"); got != "false" {
		t.Errorf("%s: ArtifactPlatformSupported=%s, want false", adr0024StubSource, got)
	}
}

// TestADR0024UnsupportedPlatformRefusalIsTyped requires both entry points of
// the off-platform stub to consist of exactly one statement: return nothing
// and ArtifactFailure("ARTIFACT_PLATFORM_UNSUPPORTED", nil).
func TestADR0024UnsupportedPlatformRefusalIsTyped(t *testing.T) {
	stub, _ := adr0024Parse(t, adr0024StubSource)
	found := map[string]bool{}
	for _, decl := range stub.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || (fn.Name.Name != "PrepareArtifactFiles" && fn.Name.Name != "Collect") {
			continue
		}
		found[fn.Name.Name] = true
		if fn.Body == nil || len(fn.Body.List) != 1 {
			t.Errorf("%s: want a single refusing return", fn.Name.Name)
			continue
		}
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 2 {
			t.Errorf("%s: want `return nil, <refusal>`", fn.Name.Name)
			continue
		}
		if value, ok := ret.Results[0].(*ast.Ident); !ok || value.Name != "nil" {
			t.Errorf("%s: an unsupported platform must return no files", fn.Name.Name)
		}
		call, ok := ret.Results[1].(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			t.Errorf("%s: the refusal must be an ArtifactFailure", fn.Name.Name)
			continue
		}
		if callee, ok := call.Fun.(*ast.Ident); !ok || callee.Name != "ArtifactFailure" {
			t.Errorf("%s: the refusal must be an ArtifactFailure", fn.Name.Name)
			continue
		}
		reason, ok := call.Args[0].(*ast.BasicLit)
		if !ok || reason.Kind != token.STRING {
			t.Errorf("%s: the reason must be a string literal", fn.Name.Name)
			continue
		}
		if got, _ := strconv.Unquote(reason.Value); got != "ARTIFACT_PLATFORM_UNSUPPORTED" {
			t.Errorf("%s refuses with %q, want ARTIFACT_PLATFORM_UNSUPPORTED", fn.Name.Name, got)
		}
	}
	for _, name := range []string{"PrepareArtifactFiles", "Collect"} {
		if !found[name] {
			t.Errorf("%s declares no %s", adr0024StubSource, name)
		}
	}
	// The reason is a member of the published vocabulary, so a consumer can
	// match it; this fails if the stub and the vocabulary drift apart.
	if !strings.Contains(" "+strings.Join(ArtifactFailureReasons(), " ")+" ", " ARTIFACT_PLATFORM_UNSUPPORTED ") {
		t.Error("ARTIFACT_PLATFORM_UNSUPPORTED is missing from ArtifactFailureReasons")
	}
}
