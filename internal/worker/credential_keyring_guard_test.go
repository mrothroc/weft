package worker

import (
	"encoding/json"
	"errors"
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

// memoryKeyring is a fixture-local raw backend. Tests bind it to one source or
// chain, so no test mutates process-wide keyring state.
type memoryKeyring struct {
	items  map[string]string
	err    error
	failOp string
	calls  []string
}

func newMemoryKeyring() *memoryKeyring { return &memoryKeyring{items: map[string]string{}} }

func (m *memoryKeyring) set(service, account, secret string) error {
	m.calls = append(m.calls, "Set "+account)
	if m.err != nil && (m.failOp == "" || m.failOp == "Set") {
		return m.err
	}
	m.items[service+"/"+account] = secret
	return nil
}

func (m *memoryKeyring) get(service, account string) (string, error) {
	m.calls = append(m.calls, "Get "+account)
	if m.err != nil && (m.failOp == "" || m.failOp == "Get") {
		return "", m.err
	}
	secret, ok := m.items[service+"/"+account]
	if !ok {
		return "", errKeyringNotFound
	}
	return secret, nil
}

func (m *memoryKeyring) delete(service, account string) error {
	m.calls = append(m.calls, "Delete "+account)
	if m.err != nil && (m.failOp == "" || m.failOp == "Delete") {
		return m.err
	}
	if _, ok := m.items[service+"/"+account]; !ok {
		return errKeyringNotFound
	}
	delete(m.items, service+"/"+account)
	return nil
}

func refusalOf(t *testing.T, call func()) (refusal *KeychainRefusal) {
	t.Helper()
	defer func() {
		value := recover()
		var ok bool
		if refusal, ok = value.(*KeychainRefusal); !ok {
			t.Fatalf("recovered %v (%T), want *KeychainRefusal", value, value)
		}
	}()
	call()
	t.Fatal("system keychain operation returned in test mode")
	return nil
}

func TestGuardDelegatesOutsideTestMode(t *testing.T) {
	raw := newMemoryKeyring()
	guard := guardedSystemKeyring{raw: raw, testMode: func() bool { return false }, receipt: func() string { return "" }}
	if err := guard.set(keychainCredentialService, "w", "secret"); err != nil {
		t.Fatal(err)
	}
	if got, err := guard.get(keychainCredentialService, "w"); err != nil || got != "secret" {
		t.Fatalf("get = %q, %v", got, err)
	}
	if err := guard.delete(keychainCredentialService, "w"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(raw.calls, ",") != "Set w,Get w,Delete w" {
		t.Fatalf("raw calls = %v", raw.calls)
	}
}

func TestGuardRefusesEveryOperationInTestModeBeforeTheRawBackend(t *testing.T) {
	for _, tc := range []struct {
		op      string
		account string
		class   string
		call    func(keyringPort)
	}{
		{"Set", keychainProbeAccount, "probe", func(k keyringPort) { _ = k.set(keychainCredentialService, keychainProbeAccount, "probe") }},
		{"Get", "weft-worker-probe", "worker", func(k keyringPort) { _, _ = k.get(keychainCredentialService, "weft-worker-probe") }},
		{"Delete", "worker-a", "worker", func(k keyringPort) { _ = k.delete(keychainCredentialService, "worker-a") }},
	} {
		t.Run(tc.op, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "receipt")
			if err := os.WriteFile(receipt, nil, 0600); err != nil {
				t.Fatal(err)
			}
			raw := newMemoryKeyring()
			guard := guardedSystemKeyring{raw: raw, testMode: func() bool { return true }, receipt: func() string { return receipt }}
			refusal := refusalOf(t, func() { tc.call(guard) })
			if len(raw.calls) != 0 {
				t.Fatalf("raw backend reached: %v", raw.calls)
			}
			if refusal.Operation != tc.op || refusal.AccountClass != tc.class || !strings.Contains(refusal.Error(), keychainRefusalDiagnostic) {
				t.Fatalf("refusal = %+v (%v)", refusal, refusal)
			}
			data, err := os.ReadFile(receipt)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &record); err != nil {
				t.Fatalf("receipt %q: %v", data, err)
			}
			if record["diagnostic"] != keychainRefusalDiagnostic || record["operation"] != tc.op ||
				record["service"] != keychainCredentialService || record["account_class"] != tc.class {
				t.Fatalf("receipt record = %v", record)
			}
			if strings.Contains(string(data), tc.account) && tc.class == "worker" {
				t.Fatalf("receipt leaks the raw account: %s", data)
			}
		})
	}
}

func TestGuardRefusesWithoutReceiptAndNeverCreatesOne(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	for _, path := range []string{"", missing} {
		guard := guardedSystemKeyring{raw: newMemoryKeyring(), testMode: func() bool { return true }, receipt: func() string { return path }}
		refusal := refusalOf(t, func() { _ = guard.set(keychainCredentialService, keychainProbeAccount, "probe") })
		if path != "" && refusal.ReceiptErr == nil {
			t.Fatal("refusal did not report the receipt write failure")
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("guard created a receipt: %v", err)
	}
}

func TestSourceOperationsUseTheBoundBackend(t *testing.T) {
	memory := newMemoryKeyring()
	source := newKeychainCredentialSource("worker-bound", nil, memory)
	keychain, ok := source.(*KeychainCredentialSource)
	if !ok {
		t.Fatalf("source = %T, want keychain source", source)
	}
	if err := keychain.Save(keychainTestCredential("worker-bound")); err != nil {
		t.Fatal(err)
	}
	if _, ok := memory.items[keychainCredentialService+"/worker-bound"]; !ok {
		t.Fatalf("bound backend did not receive the save: %v", memory.calls)
	}
}

// TestKeychainLibraryHasOneThinOwner proves the static half of the guard:
// go-keyring is imported by exactly one workspace file, that file only
// delegates, and only the untagged guard constructs it.
func TestKeychainLibraryHasOneThinOwner(t *testing.T) {
	root := repositoryRoot(t)
	const owner = "internal/worker/credential_keyring_system.go"
	var importers, factoryUsers []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, spec := range file.Imports {
			if value, _ := strconv.Unquote(spec.Path.Value); value == "github.com/zalando/go-keyring" {
				importers = append(importers, rel)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == "newSystemKeyring" {
				factoryUsers = append(factoryUsers, rel)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(importers, ",") != owner {
		t.Fatalf("go-keyring importers = %v, want only %s", importers, owner)
	}
	allowed := map[string]bool{
		owner: true,
		"internal/worker/credential_keyring_disabled.go": true,
		"internal/worker/credential_keyring_guard.go":    true,
		// Compiled only where the disabled adapter replaces the platform one.
		"internal/worker/credential_keyring_disabled_test.go": true,
	}
	guardUses := 0
	for _, user := range factoryUsers {
		if !allowed[user] {
			t.Errorf("newSystemKeyring referenced outside the guard: %s", user)
		}
		if user == "internal/worker/credential_keyring_guard.go" {
			guardUses++
		}
	}
	if guardUses != 1 {
		t.Errorf("guard references newSystemKeyring %d times, want 1", guardUses)
	}
	assertThinSystemAdapter(t, filepath.Join(root, owner))
}

// assertThinSystemAdapter pins the native adapter's shape: one factory, the
// three port methods, and nothing that could admit, select or probe.
func assertThinSystemAdapter(t *testing.T, path string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var funcs []string
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			funcs = append(funcs, d.Name.Name)
		case *ast.GenDecl:
			if d.Tok == token.VAR || d.Tok == token.CONST {
				t.Errorf("native adapter declares %s; it must hold no state or switches", d.Tok)
			}
		}
	}
	if strings.Join(funcs, ",") != "newSystemKeyring,set,get,delete,translate" {
		t.Errorf("native adapter functions = %v, want newSystemKeyring,set,get,delete,translate", funcs)
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root (go.work) not found")
		}
		dir = parent
	}
}

func TestCredentialConstructorOwnerRefusesNewPackage(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "newpackage")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const source = `package newpackage
import w "wefthq.dev/weft/internal/worker"
var _ = w.NewDefaultLoadChain
var _ = w.NewDefaultLoadChainNoEnv
var _ = w.NewKeychainCredentialSource
`
	if err := os.WriteFile(filepath.Join(dir, "raw.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	violations, err := credentialConstructorViolations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 3 {
		t.Fatalf("expected three unowned constructor references, got %v", violations)
	}
}

func TestCredentialConstructorsAreOwnedByCLI(t *testing.T) {
	violations, err := credentialConstructorViolations(repositoryRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Error(violation)
	}
}

func credentialConstructorViolations(root string) ([]string, error) {
	var violations []string
	positions := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch filepath.ToSlash(filepath.Dir(rel)) {
		case "internal/cli", "internal/worker":
			return nil
		}
		file, err := parser.ParseFile(positions, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			if importPath != "wefthq.dev/weft/internal/worker" {
				continue
			}
			alias := "worker"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			if alias == "." {
				violations = append(violations, positions.Position(spec.Pos()).String()+": dot import obscures worker constructor ownership")
				continue
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if sel, ok := node.(*ast.SelectorExpr); ok {
					pkg, imported := sel.X.(*ast.Ident)
					if imported && pkg.Name == alias && isCredentialConstructor(sel.Sel.Name) {
						violations = append(violations, positions.Position(sel.Pos()).String()+": "+sel.Sel.Name+" belongs to internal/cli")
					}
				}
				return true
			})
		}
		return nil
	})
	return violations, err
}

func isCredentialConstructor(name string) bool {
	switch name {
	case "NewDefaultLoadChain", "NewDefaultLoadChainNoEnv", "NewKeychainCredentialSource":
		return true
	default:
		return false
	}
}
