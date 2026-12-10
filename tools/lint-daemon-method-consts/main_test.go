package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The selftests run the scanner against synthetic trees so the guard's
// firing behavior is proven without depending on (or polluting) the real
// repo layout. The canonical fixture mimics internal/daemon/daemonproto's
// shape: a non-test file declaring underscore-bearing string consts.

const canonicalFixture = `package daemonproto

const ComponentDaemon = "daemon"

const (
	MethodWorkerRegister = "worker_register"
	MethodWorkerLease    = "worker_lease"
	MethodSchedulerLease = "scheduler_lease"
)

const CodeLeaseExpired = "LEASE_EXPIRED"
`

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runScan(t *testing.T, files map[string]string) map[string][]constDecl {
	t.Helper()
	files["internal/daemon/daemonproto/methods.go"] = canonicalFixture
	root := writeTree(t, files)
	canonical, err := extractCanonical(filepath.Join(root, "internal/daemon/daemonproto"))
	if err != nil {
		t.Fatalf("extractCanonical: %v", err)
	}
	violations, err := scanTree(root, "internal/daemon/daemonproto", canonical)
	if err != nil {
		t.Fatalf("scanTree: %v", err)
	}
	return violations
}

func TestCanonicalSetExcludesGenericValues(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/daemon/daemonproto/methods.go": canonicalFixture,
	})
	canonical, err := extractCanonical(filepath.Join(root, "internal/daemon/daemonproto"))
	if err != nil {
		t.Fatalf("extractCanonical: %v", err)
	}
	if _, ok := canonical["daemon"]; ok {
		t.Error(`canonical set must exclude the underscore-free component name "daemon"`)
	}
	for _, want := range []string{"worker_register", "worker_lease", "scheduler_lease", "LEASE_EXPIRED"} {
		if _, ok := canonical[want]; !ok {
			t.Errorf("canonical set missing %q", want)
		}
	}
}

func TestFiresOnDuplicateConstBlock(t *testing.T) {
	violations := runScan(t, map[string]string{
		"internal/cli/backend.go": `package cli

const (
	methodWorkerRegister = "worker_register"
	methodWorkerLease    = "worker_lease"
)
`,
	})
	if len(violations) != 1 {
		t.Fatalf("want 1 violating file for a 2-const mirror block, got %d: %v", len(violations), violations)
	}
}

func TestFiresAcrossSeparateConstDeclsInOneFile(t *testing.T) {
	// A mirror split into two separate const declarations is still one
	// duplicate vocabulary block — grouping is per file, not per decl.
	violations := runScan(t, map[string]string{
		"plugins/other/bridge.go": `package other

const methodWorkerRegister = "worker_register"
const codeLeaseExpired = "LEASE_EXPIRED"
`,
	})
	if len(violations) != 1 {
		t.Fatalf("want 1 violating file for split const decls, got %d", len(violations))
	}
}

func TestIgnoresSingleConst(t *testing.T) {
	violations := runScan(t, map[string]string{
		"internal/cli/one.go": `package cli

const someEvent = "worker_register"
`,
	})
	if len(violations) != 0 {
		t.Fatalf("a single canonical const must not fire (not a block), got %v", violations)
	}
}

func TestIgnoresCallSiteLiterals(t *testing.T) {
	violations := runScan(t, map[string]string{
		"plugins/weft-local/pluginserver/bridge_test.go": `package pluginserver

func call(m string, p any) any { return nil }

func exercise() {
	_ = call("worker_register", nil)
	_ = call("worker_lease", nil)
	_ = call("scheduler_lease", nil)
}
`,
	})
	if len(violations) != 0 {
		t.Fatalf("call-site string literals must not fire, got %v", violations)
	}
}

func TestIgnoresNonCanonicalConsts(t *testing.T) {
	violations := runScan(t, map[string]string{
		"internal/cli/other.go": `package cli

const (
	a = "some_other_method"
	b = "another_value"
)
`,
	})
	if len(violations) != 0 {
		t.Fatalf("non-canonical const values must not fire, got %v", violations)
	}
}

func TestAllowTokenSuppresses(t *testing.T) {
	violations := runScan(t, map[string]string{
		"internal/cli/allowed.go": `package cli

const (
	m1 = "worker_register" // weft:allow-daemon-method-const KB: selftest fixture
	m2 = "worker_lease"    // weft:allow-daemon-method-const KB: selftest fixture
)
`,
	})
	if len(violations) != 0 {
		t.Fatalf("allow-token lines must be suppressed, got %v", violations)
	}
}

func TestAllowTokenIsPerLine(t *testing.T) {
	// Token on one line must not suppress the other const; one remaining
	// canonical const is below the block threshold, so nothing fires —
	// but THREE consts with one allowed leaves two, which must fire.
	violations := runScan(t, map[string]string{
		"internal/cli/partial.go": `package cli

const (
	m1 = "worker_register" // weft:allow-daemon-method-const KB: selftest fixture
	m2 = "worker_lease"
	m3 = "scheduler_lease"
)
`,
	})
	if len(violations) != 1 {
		t.Fatalf("two unallowed canonical consts must still fire, got %v", violations)
	}
	for _, decls := range violations {
		if len(decls) != 2 {
			t.Fatalf("want 2 reported consts (allowed line excluded), got %d", len(decls))
		}
	}
}

func TestCanonicalDirIsExempt(t *testing.T) {
	// The canonical package itself (including its tests, e.g.
	// wire_pin_test.go pinning every literal) must never fire.
	violations := runScan(t, map[string]string{
		"internal/daemon/daemonproto/wire_pin_test.go": `package daemonproto

const (
	pinnedRegister = "worker_register"
	pinnedLease    = "worker_lease"
)
`,
	})
	if len(violations) != 0 {
		t.Fatalf("canonical dir must be exempt, got %v", violations)
	}
}

func TestSkipsVendorAndGenerated(t *testing.T) {
	violations := runScan(t, map[string]string{
		"vendor/dep/mirror.go": `package dep

const (
	a = "worker_register"
	b = "worker_lease"
)
`,
		"internal/cli/proto.gen.go": `package cli

const (
	a = "worker_register"
	b = "worker_lease"
)
`,
	})
	if len(violations) != 0 {
		t.Fatalf("vendor/ and generated files must be skipped, got %v", violations)
	}
}

func TestExtractCanonicalFailsLoudWhenEmpty(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/daemon/daemonproto/empty.go": "package daemonproto\n",
	})
	if _, err := extractCanonical(filepath.Join(root, "internal/daemon/daemonproto")); err == nil {
		t.Fatal("extractCanonical must fail loud when the canonical package yields no vocabulary (vacuous guard)")
	}
}
