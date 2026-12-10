//go:build unix

package e2eutil

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// BuildNativeShortLeaseProvider compiles private fixture glue against unchanged
// current native handlers. The existing binding factory configures its actual
// leaser before registration exposes a grant; stored deadlines use time.Now.
func BuildNativeShortLeaseProvider(t *testing.T) string {
	t.Helper()
	root := FindRepoRoot()
	snapshot := t.TempDir()
	sourceRoot, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sourceRoot.Close() }()
	snapshotRoot, err := os.OpenRoot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshotRoot.Close() }()
	err = fs.WalkDir(sourceRoot.FS(), ".", func(relative string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		first := strings.Split(relative, string(filepath.Separator))[0]
		switch first {
		case ".git", ".lane", ".weft", ".projectdb", ".claude", "weft", "weft-local", "AGENTS.local.md":
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "node_modules" && entry.IsDir() {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			return snapshotRoot.MkdirAll(relative, 0700)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := sourceRoot.Readlink(relative)
			if err != nil {
				return err
			}
			return snapshotRoot.Symlink(target, relative)
		}
		in, err := sourceRoot.Open(relative)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		out, err := snapshotRoot.OpenFile(relative, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(root, "plugins", "weft-local", "pluginserver", "bridge_daemon_worker.go")
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	parsed, err := parser.ParseFile(set, sourcePath, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var registrar string
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "RegisterDaemonWorkerHandlers" {
			registrar = string(source[set.Position(fn.Pos()).Offset:set.Position(fn.End()).Offset])
		}
	}
	if registrar == "" || strings.Count(registrar, "return newDaemonWorkerBackend(p)") != 1 || strings.Count(registrar, "return b.handleRegister") != 1 {
		t.Fatal("native registrar factory shape drift")
	}
	registrar = strings.Replace(registrar, "func RegisterDaemonWorkerHandlers(", "func registerNativeFixtureWorker(", 1)
	registrar = strings.Replace(registrar, "return newDaemonWorkerBackend(p)", "return nativeFixtureBackend(p)", 1)
	registrar = strings.Replace(registrar, "return b.handleRegister", "return nativeFixtureRegister(b)", 1)
	template, err := os.ReadFile(filepath.Join(root, "test", "e2e", "testdata", "unified-native", "provider.txt"))
	if err != nil {
		t.Fatal(err)
	}
	checkNativeRegistrarRoster(t, root, template)
	WritePublicationFixture(t, filepath.Join(snapshot, "plugins", "weft-local", "pluginserver", "unified_native_fixture_test.go"), string(template)+"\n"+registrar+"\n", 0600)
	binary := filepath.Join(t.TempDir(), "native-provider.test")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-c", "-buildvcs=false", "-p", "1", "-o", binary, "./plugins/weft-local/pluginserver")
	cmd.Dir = snapshot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile native short-TTL fixture: %v\n%s", err, out)
	}
	warm := exec.CommandContext(t.Context(), binary, "-test.list=^TestUnifiedNativeProvider$")
	if out, err := warm.CombinedOutput(); err != nil || !strings.Contains(string(out), "TestUnifiedNativeProvider") {
		t.Fatalf("warm native helper before grants: %v %s", err, out)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	src := sha256.Sum256(source)
	glue := sha256.Sum256(append(template, []byte(registrar)...))
	t.Logf("native short-TTL provenance: binary_sha256=%s registrar_source_sha256=%s glue_sha256=%s", hex.EncodeToString(sum[:]), hex.EncodeToString(src[:]), hex.EncodeToString(glue[:]))
	return binary
}

func checkNativeRegistrarRoster(t *testing.T, root string, template []byte) {
	t.Helper()
	const drift = "complete native registrar roster drift: "
	files := token.NewFileSet()
	pluginDir := filepath.Join(root, "plugins", "weft-local", "pluginserver")
	entries, err := os.ReadDir(pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	registrars := map[string]*ast.FuncDecl{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(pluginDir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Register") {
				registrars[fn.Name.Name] = fn
			}
		}
	}

	leaves := map[string]bool{}
	expanded := map[string]bool{}
	visiting := map[string]bool{}
	var expand func(string)
	expand = func(name string) {
		fn := registrars[name]
		if fn == nil {
			t.Fatalf(drift+"%s (no pluginserver declaration)", name)
		}
		if visiting[name] {
			t.Fatalf(drift+"%s (registrar cycle)", name)
		}
		if expanded[name] {
			return
		}
		visiting[name] = true
		composite := false
		if fn.Body != nil {
			for node := range ast.Preorder(fn.Body) {
				if call, ok := node.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && registrars[id.Name] != nil {
						composite = true
						expand(id.Name)
					}
				}
			}
		}
		if !composite {
			leaves[name] = true
		}
		delete(visiting, name)
		expanded[name] = true
	}

	mainAST, err := parser.ParseFile(files, filepath.Join(root, "cmd", "weft-local", "main.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for node := range ast.Preorder(mainAST) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "pluginserver" && strings.HasPrefix(selector.Sel.Name, "Register") {
			expand(selector.Sel.Name)
		}
	}
	if len(leaves) == 0 {
		t.Fatal(drift + "empty leaf roster")
	}

	templateAST, err := parser.ParseFile(files, "provider_fixture.go", template, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	templateNames := map[string]bool{}
	for node := range ast.Preorder(templateAST) {
		if id, ok := node.(*ast.Ident); ok && registrars[id.Name] != nil {
			templateNames[id.Name] = true
		}
	}
	for name := range leaves {
		if !templateNames[name] {
			t.Fatalf(drift+"%s (missing from template)", name)
		}
	}
	for name := range templateNames {
		if !leaves[name] {
			t.Fatalf(drift+"%s (extra in template)", name)
		}
	}
}
