package main

import (
	"testing"
)

// TestWalker_GateFamilyLiteral_OrderingSliceInProcess_Fails proves the guard
// fires when a hard-coded SDLC gate-family ordering list is reintroduced into
// internal/process production code — the exact construct removed in the
// core-neutrality work.
func TestWalker_GateFamilyLiteral_OrderingSliceInProcess_Fails(t *testing.T) {
	src := `package process

var gateFamily = []string{"design", "code", "plan", "release", "escalation", "verification"}
`
	dir := writeTempFileNested(t, "internal/process", "leak.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	names := map[string]bool{}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			names[v.name] = true
		}
	}
	for _, want := range []string{"design", "code", "plan", "release", "escalation", "verification"} {
		if !names[want] {
			t.Errorf("expected forbidden-gate-family-literal for %q, got %+v", want, got)
		}
	}
}

// TestWalker_GateFamilyLiteral_InlineSliceInFunctionBody_Fails proves the guard
// also catches an inline ordering slice re-added inside a function body (not
// just a top-level var).
func TestWalker_GateFamilyLiteral_InlineSliceInFunctionBody_Fails(t *testing.T) {
	src := `package process

func order() []string {
	return []string{"design", "code", "plan"}
}
`
	dir := writeTempFileNested(t, "internal/process", "leak.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" && v.name == "design" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected forbidden-gate-family-literal for inline slice, got %+v", got)
	}
}

// TestWalker_GateFamilyLiteral_SwitchCaseTag_Passes proves the guard does NOT
// false-positive on a switch-case tag (not a composite-literal element). This
// is the legitimate `case "verification":` escalation-strategy switch in
// internal/process/escalation.go.
func TestWalker_GateFamilyLiteral_SwitchCaseTag_Passes(t *testing.T) {
	src := `package process

func applyStrategy(s string) string {
	switch s {
	case "verification":
		return "verify"
	}
	return ""
}
`
	dir := writeTempFileNested(t, "internal/process", "strategy.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			t.Fatalf("did not expect gate-family-literal violation on a switch-case tag, got %+v", v)
		}
	}
}

// TestWalker_GateFamilyLiteral_MapKeysPass proves the guard does NOT
// false-positive on map keys (composite KeyValueExpr elements), so registration
// maps keyed by family name are unaffected.
func TestWalker_GateFamilyLiteral_MapKeysPass(t *testing.T) {
	src := `package process

var byFamily = map[string]int{"design": 1, "code": 2}
`
	dir := writeTempFileNested(t, "internal/process", "bykey.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			t.Fatalf("did not expect gate-family-literal violation on map keys, got %+v", v)
		}
	}
}

// TestWalker_GateFamilyLiteral_OutsideScope_Passes proves the guard is narrowly
// scoped: the same ordering slice in the plugin registration path is allowed
// (the plugin legitimately declares family names).
func TestWalker_GateFamilyLiteral_OutsideScope_Passes(t *testing.T) {
	src := `package gateprovider

var order = []string{"design", "code", "plan"}
`
	dir := writeTempFileNested(t, "plugins/weft-local/gateprovider", "order.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			t.Fatalf("did not expect gate-family-literal violation outside scope, got %+v", v)
		}
	}
}

// TestWalker_GateFamilyLiteral_TestFileExcluded proves the guard skips test
// files (fixtures legitimately use family names as workflow data).
func TestWalker_GateFamilyLiteral_TestFileExcluded(t *testing.T) {
	src := `package process

var fixture = []string{"design", "code", "plan"}
`
	dir := writeTempFileNested(t, "internal/process", "fixture_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			t.Fatalf("did not expect gate-family-literal violation in _test.go, got %+v", v)
		}
	}
}

// TestWalker_GateFamilyLiteral_WithAllowlist_Passes proves an inline
// purity-allow marker exempts an intentional occurrence.
func TestWalker_GateFamilyLiteral_WithAllowlist_Passes(t *testing.T) {
	src := `package process

var order = []string{"design", "code"} // purity-allow:test-fixture intentional
`
	dir := writeTempFileNested(t, "internal/process", "allowed.go", src)
	got, err := lintWithAllowlist(dir, "", nil)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-gate-family-literal" {
			t.Fatalf("did not expect gate-family-literal violation with purity-allow marker, got %+v", v)
		}
	}
}
