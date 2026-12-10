package workerscope

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestSystemScopeReaderReturnsEntropyError(t *testing.T) {
	want := errors.New("entropy unavailable")
	previous := rand.Reader
	rand.Reader = failingReader{want}
	t.Cleanup(func() { rand.Reader = previous })
	got, err := current().read(make([]byte, scopeBytes))
	if got != 0 || !errors.Is(err, want) {
		t.Fatalf("read = %d, %v, want entropy refusal", got, err)
	}
}

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestActiveRequiresTestBinaryOrTestHostBuild(t *testing.T) {
	for _, tc := range []struct {
		tagged, testing, want bool
	}{
		{false, false, false},
		{true, false, true},
		{false, true, true},
		{true, true, true},
	} {
		if got := active(tc.tagged, tc.testing); got != tc.want {
			t.Errorf("active(tagged=%v, testing=%v) = %v, want %v", tc.tagged, tc.testing, got, tc.want)
		}
	}
}

func TestGoTestBinaryIsTestMode(t *testing.T) {
	if !TestMode() {
		t.Fatal("TestMode() = false inside a go test binary")
	}
}

func TestReleaseModeIgnoresPrivateKeys(t *testing.T) {
	r := resolver{active: false, getenv: env(map[string]string{
		ScopeEnv: "not-even-valid",
		GuardEnv: "/somewhere/receipt",
	}), read: func([]byte) (int, error) { t.Fatal("release mode drew randomness"); return 0, nil }}
	scope, err := r.scope()
	if err != nil || scope != "" {
		t.Fatalf("release scope = %q, %v; want empty and nil", scope, err)
	}
	if got := r.receipt(); got != "" {
		t.Fatalf("release receipt = %q, want empty", got)
	}
}

func TestInheritedScopeIsShared(t *testing.T) {
	const inherited = "0123456789abcdef0123456789abcdef"
	r := resolver{active: true, getenv: env(map[string]string{ScopeEnv: inherited}), read: func([]byte) (int, error) {
		t.Fatal("inherited scope drew randomness")
		return 0, nil
	}}
	scope, err := r.scope()
	if err != nil || scope != inherited {
		t.Fatalf("scope = %q, %v; want inherited", scope, err)
	}
}

func TestMalformedScopeRefuses(t *testing.T) {
	for _, value := range []string{"short", strings.Repeat("A", 32), strings.Repeat("g", 32), strings.Repeat("a", 33)} {
		r := resolver{active: true, getenv: env(map[string]string{ScopeEnv: value}), read: func([]byte) (int, error) {
			t.Fatal("malformed scope drew randomness")
			return 0, nil
		}}
		if _, err := r.scope(); err == nil || !strings.Contains(err.Error(), ScopeEnv) {
			t.Errorf("scope(%q) error = %v, want refusal naming %s", value, err, ScopeEnv)
		}
	}
}

func TestAbsentScopeGeneratesProcessLocalNonce(t *testing.T) {
	r := resolver{active: true, getenv: env(nil), read: func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xab
		}
		return len(b), nil
	}}
	scope, err := r.scope()
	if err != nil {
		t.Fatal(err)
	}
	if scope != strings.Repeat("ab", 16) {
		t.Fatalf("generated scope = %q", scope)
	}
}

func TestRandomnessFailureRefusesWithoutFallback(t *testing.T) {
	r := resolver{active: true, getenv: env(nil), read: func([]byte) (int, error) { return 0, errors.New("entropy unavailable") }}
	scope, err := r.scope()
	if err == nil || scope != "" {
		t.Fatalf("scope = %q, %v; want refusal", scope, err)
	}
	if _, err := r.stableWorkerID(); err == nil {
		t.Fatal("stableWorkerID succeeded without randomness")
	}
}

func TestTestIdentitiesStayOutsideProductionNamespace(t *testing.T) {
	const inherited = "0123456789abcdef0123456789abcdef"
	r := resolver{active: true, getenv: env(map[string]string{ScopeEnv: inherited})}
	stable, err := r.stableWorkerID()
	if err != nil || stable != "weft-test-worker-"+inherited {
		t.Fatalf("stable = %q, %v", stable, err)
	}
	if strings.HasPrefix(stable, ProductionStablePrefix) {
		t.Fatalf("stable test id %q uses the production prefix", stable)
	}
	local, err := r.localWorkerPrefix()
	if err != nil || local != "worker-test-"+inherited {
		t.Fatalf("local prefix = %q, %v", local, err)
	}
}

func TestRefuseProductionIdentityOnlyInTestMode(t *testing.T) {
	if err := RefuseProductionIdentity(ProductionStablePrefix + "host"); err == nil {
		t.Fatal("test mode admitted a production stable worker id")
	}
	if err := RefuseProductionIdentity("weft-test-worker-0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("test id refused: %v", err)
	}
	if err := (resolver{active: false}).refuseProductionIdentity(ProductionStablePrefix + "host"); err != nil {
		t.Fatalf("release mode refused a production id: %v", err)
	}
}

func TestGeneratedScopeIsFixedForTheProcess(t *testing.T) {
	draws := 0
	cache := &generatedScope{}
	r := resolver{active: true, getenv: env(nil), generated: cache, read: func(b []byte) (int, error) {
		draws++
		fill := byte(0x10)
		if draws > 1 {
			fill = 0x20
		}
		for i := range b {
			b[i] = fill
		}
		return len(b), nil
	}}
	first, err := r.scope()
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.scope()
	if err != nil || second != first || draws != 1 {
		t.Fatalf("second scope = %q (%v), first %q, draws %d; want one fixed draw", second, err, first, draws)
	}
}

// TestReceiptIsFixedAtStartup: a test that redirects or clears the guard key
// after startup cannot move where its keychain attempts are recorded.
func TestReceiptIsFixedAtStartup(t *testing.T) {
	before := Receipt()
	t.Setenv(GuardEnv, "/redirected/receipt")
	if got := Receipt(); got != before {
		t.Fatalf("Receipt() after t.Setenv = %q, want the startup value %q", got, before)
	}
	t.Setenv(GuardEnv, "")
	if got := Receipt(); got != before {
		t.Fatalf("Receipt() after clearing = %q, want the startup value %q", got, before)
	}
}

// TestGuardKeyHasFewOwners keeps the receipt key out of reach: only the scope
// owner and the runtimeenv transfer name it in production code, and only
// these tests name it in test code. It is a text match over Go files: a key
// assembled by concatenation, or named in a non-Go script, is out of scope.
// That is accepted for trusted test code.
func TestGuardKeyHasFewOwners(t *testing.T) {
	root := repositoryRoot(t)
	allowed := map[string]bool{
		"internal/worker/workerscope/scope.go":                       true,
		"internal/worker/workerscope/scope_test.go":                  true,
		"internal/testutil/runtimeenv/worker.go":                     true,
		"internal/testutil/runtimeenv/worker_test.go":                true,
		"test/e2e/internal/e2eutil/cli_env_test.go":                  true,
		"internal/cli/processtest/worker_keychain_inertness_test.go": true,
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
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
		data, err := tree.ReadFile(rel)
		if err != nil {
			return err
		}
		text := string(data)
		if !strings.Contains(text, "GuardEnv") && !strings.Contains(text, "GO_WEFT_TEST_WORKER_GUARD") {
			return nil
		}
		if rel = filepath.ToSlash(rel); !allowed[rel] {
			t.Errorf("%s names the worker guard key; only the scope owner and runtimeenv may", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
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
