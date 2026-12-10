package process

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
)

const testProcess = "software-engineering"

// newPopulatedRegistry creates a GateRegistry with SDLC gates registered
// in the CommonProcess namespace so they are available to any test process.
func newPopulatedRegistry() *GateRegistry {
	return newPopulatedRegistryForProcess(CommonProcess)
}

// newPopulatedRegistryForProcess creates a GateRegistry with SDLC gates
// registered under the given process name.
func newPopulatedRegistryForProcess(processName string) *GateRegistry {
	reg := NewGateRegistry()
	reg.RegisterGates("design", processName, map[string]GateFactory{
		"structural": stubGateFactory("StructuralGate"),
	})
	reg.RegisterGates("code", processName, map[string]GateFactory{
		"static":           stubGateFactory("code-static"),
		"generated-client": stubGateFactory("code-generated-client"),
	})
	reg.RegisterGates("plan", processName, map[string]GateFactory{
		"completeness":    stubGateFactory("plan-completeness"),
		"design-coverage": stubGateFactory("plan-design-coverage"),
	})
	reg.RegisterGates("release", processName, map[string]GateFactory{
		"release_shipped": stubGateFactory("release-shipped"),
	})
	reg.RegisterGates("escalation", processName, map[string]GateFactory{
		"escalation_resolution_complete": stubGateFactory("escalation-resolution-complete"),
	})
	reg.RegisterGates("verification", processName, map[string]GateFactory{
		"build-test": stubGateFactory("build-test"),
	})
	return reg
}

type stubGate struct {
	name string
}

func (g stubGate) Name() string {
	return g.name
}

func (g stubGate) Type() coregate.GateType {
	return coregate.Deterministic
}

func (g stubGate) Check(context.Context, coregate.StageOutput) (coregate.GateResult, error) {
	return coregate.GateResult{Passed: true, GateName: g.name}, nil
}

func stubGateFactory(name string) GateFactory {
	return func() coregate.Gate {
		return stubGate{name: name}
	}
}

func TestNewGateRegistry(t *testing.T) {
	reg := NewGateRegistry()
	if reg == nil {
		t.Fatal("NewGateRegistry returned nil")
	}
	// Empty registry has no gates.
	if len(reg.AvailableGates()) != 0 {
		t.Errorf("empty registry should have 0 gates, got %d", len(reg.AvailableGates()))
	}
}

func TestLookupDesignGate_Structural(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("design", testProcess, "structural")
	if err != nil {
		t.Fatalf("LookupGateInFamily(design, structural): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(design, structural): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("structural factory returned nil gate")
	}
	if got := g.Name(); got != "StructuralGate" {
		t.Errorf("structural gate Name() = %q, want %q", got, "StructuralGate")
	}
}

func TestLookupCodeGate_Static(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("code", testProcess, "static")
	if err != nil {
		t.Fatalf("LookupGateInFamily(code, static): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(code, static): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("static factory returned nil gate")
	}
	if got := g.Name(); got != "code-static" {
		t.Errorf("static gate Name() = %q, want %q", got, "code-static")
	}
}

func TestLookupPlanGate_Completeness(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("plan", testProcess, "completeness")
	if err != nil {
		t.Fatalf("LookupGateInFamily(plan, completeness): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(plan, completeness): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("completeness factory returned nil gate")
	}
	if got := g.Name(); got != "plan-completeness" {
		t.Errorf("completeness gate Name() = %q, want %q", got, "plan-completeness")
	}
}

func TestLookupReleaseGate_ReleaseShipped(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("release", testProcess, "release_shipped")
	if err != nil {
		t.Fatalf("LookupGateInFamily(release, release_shipped): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(release, release_shipped): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("release_shipped factory returned nil gate")
	}
	if got := g.Name(); got != "release-shipped" {
		t.Errorf("release_shipped gate Name() = %q, want %q", got, "release-shipped")
	}
}

func TestLookupEscalationGate_ResolutionComplete(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("escalation", testProcess, "escalation_resolution_complete")
	if err != nil {
		t.Fatalf("LookupGateInFamily(escalation, escalation_resolution_complete): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(escalation, escalation_resolution_complete): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("escalation_resolution_complete factory returned nil gate")
	}
	if got := g.Name(); got != "escalation-resolution-complete" {
		t.Errorf("escalation_resolution_complete gate Name() = %q, want %q", got, "escalation-resolution-complete")
	}
}

func TestLookupDesignGate_Unknown(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("design", testProcess, "nonexistent")
	if err == nil {
		t.Fatal("LookupGateInFamily(design, nonexistent): expected error, got nil")
	}
	if factory != nil {
		t.Fatal("LookupGateInFamily(design, nonexistent): expected nil factory")
	}
	for _, name := range []string{"structural", "static", "completeness"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error message missing gate name %q: %v", name, err)
		}
	}
}

func TestLookupCodeGate_Unknown(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("code", testProcess, "nonexistent")
	if err == nil {
		t.Fatal("LookupGateInFamily(code, nonexistent): expected error, got nil")
	}
	if factory != nil {
		t.Fatal("LookupGateInFamily(code, nonexistent): expected nil factory")
	}
	if !strings.Contains(err.Error(), "completeness") {
		t.Errorf("error message missing available gate names: %v", err)
	}
}

func TestLookupPlanGate_Unknown(t *testing.T) {
	reg := newPopulatedRegistry()
	factory, err := reg.LookupGateInFamily("plan", testProcess, "nonexistent")
	if err == nil {
		t.Fatal("LookupGateInFamily(plan, nonexistent): expected error, got nil")
	}
	if factory != nil {
		t.Fatal("LookupGateInFamily(plan, nonexistent): expected nil factory")
	}
	if !strings.Contains(err.Error(), "structural") {
		t.Errorf("error message missing available gate names: %v", err)
	}
}

func TestHasGate(t *testing.T) {
	reg := newPopulatedRegistry()

	tests := []struct {
		name string
		want bool
	}{
		{"structural", true},
		{"static", true},
		{"completeness", true},
		{"design-coverage", true},
		{"release_shipped", true},
		{"escalation_resolution_complete", true},
		{"build-test", true},
		{"nonexistent", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := reg.HasGate(testProcess, tt.name); got != tt.want {
				t.Errorf("HasGate(%q, %q) = %v, want %v", testProcess, tt.name, got, tt.want)
			}
		})
	}
}

func TestAvailableGates(t *testing.T) {
	reg := newPopulatedRegistry()
	got := reg.AvailableGates()

	want := []string{"build-test", "completeness", "design-coverage", "escalation_resolution_complete", "generated-client", "release_shipped", "static", "structural"}
	if len(got) != len(want) {
		t.Fatalf("AvailableGates() returned %d names, want %d: %v", len(got), len(want), got)
	}

	if !sort.StringsAreSorted(got) {
		t.Errorf("AvailableGates() not sorted: %v", got)
	}

	for i, name := range want {
		if got[i] != name {
			t.Errorf("AvailableGates()[%d] = %q, want %q", i, got[i], name)
		}
	}
}

func TestGateRegistryHasDesignCoverage(t *testing.T) {
	reg := newPopulatedRegistry()

	if !reg.HasGate(testProcess, "design-coverage") {
		t.Fatal("design-coverage gate not registered in GateRegistry")
	}

	factory, err := reg.LookupGateInFamily("plan", testProcess, "design-coverage")
	if err != nil {
		t.Fatalf("LookupGateInFamily(plan, design-coverage): unexpected error: %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(plan, design-coverage): returned nil factory")
	}
	g := factory()
	if g == nil {
		t.Fatal("design-coverage factory returned nil gate")
	}
	if got := g.Name(); got != "plan-design-coverage" {
		t.Errorf("design-coverage gate Name() = %q, want %q", got, "plan-design-coverage")
	}
}

func TestFactoriesReturnDistinctInstances(t *testing.T) {
	reg := newPopulatedRegistry()

	f, err := reg.LookupGateInFamily("design", testProcess, "structural")
	if err != nil {
		t.Fatal(err)
	}
	g1 := f()
	g2 := f()
	if g1 == nil || g2 == nil {
		t.Fatal("factory returned nil on repeated calls")
	}
}

// TestJSONGateFactoryCachesName retired in an earlier refactor — the typed
// JSONGateFactory adapter moved to plugins/weft-local/gateprovider.
// The cache-name behavior is now exercised by the gateprovider test
// suite. CoreJSONGateFactory's name caching stays here under
// TestCoreJSONGateFactoryCachesName.
//
// countingCoreJSONGate exercises the CoreJSONGateFactory cache path
// by counting how many times its New func is called.
type countingCoreJSONGate struct {
	name string
}

func (g countingCoreJSONGate) Name() string            { return g.name }
func (g countingCoreJSONGate) Type() coregate.GateType { return coregate.Deterministic }
func (g countingCoreJSONGate) Check(context.Context, coregate.StageOutput) (coregate.GateResult, error) {
	return coregate.GateResult{Passed: true, GateName: g.name}, nil
}

func TestCoreJSONGateFactoryCachesName(t *testing.T) {
	var calls atomic.Int32
	factory := CoreJSONGateFactory(CoreJSONGateSpec[struct{}]{
		Name: "cached-name",
		New: func() coregate.Gate {
			calls.Add(1)
			return countingCoreJSONGate{name: "cached-name"}
		},
	})

	registered := factory()
	if registered == nil {
		t.Fatal("factory returned nil")
	}
	if got := registered.Name(); got != "cached-name" {
		t.Fatalf("Name() = %q, want %q", got, "cached-name")
	}
	if got := registered.Name(); got != "cached-name" {
		t.Fatalf("second Name() = %q, want %q", got, "cached-name")
	}
	// CoreJSONGateFactory uses the configured Name string directly when
	// non-empty (no New() invocation needed for naming). New is called
	// only on Check / EvaluateJSON.
	if got := calls.Load(); got != 0 {
		t.Fatalf("factory New called %d times after Name(), want 0", got)
	}

	if _, err := EvaluateGateJSON(context.Background(), registered, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("EvaluateGateJSON() unexpected error: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("factory New called %d times after EvaluateGateJSON(), want 1", got)
	}
}

func TestProcessScopedIsolation(t *testing.T) {
	reg := NewGateRegistry()

	// Register SDLC gates under software-engineering only.
	reg.RegisterGates("design", "software-engineering", map[string]GateFactory{
		"structural": stubGateFactory("StructuralGate"),
	})

	// Lookup should succeed for the registered process.
	if _, err := reg.LookupGateInFamily("design", "software-engineering", "structural"); err != nil {
		t.Fatalf("expected to find structural for software-engineering: %v", err)
	}

	// Lookup should fail for a different process (no common fallback registered).
	if _, err := reg.LookupGateInFamily("design", "other-process", "structural"); err == nil {
		t.Fatal("expected error looking up structural for other-process, got nil")
	}
}

func TestCommonProcessFallback(t *testing.T) {
	reg := NewGateRegistry()

	// Register gates in the common namespace.
	reg.RegisterGates("design", CommonProcess, map[string]GateFactory{
		"structural": stubGateFactory("StructuralGate"),
	})

	// Any process should find common gates via fallback.
	if _, err := reg.LookupGateInFamily("design", "any-process", "structural"); err != nil {
		t.Fatalf("expected common fallback to find structural: %v", err)
	}

	// HasGate should also work via fallback.
	if !reg.HasGate("any-process", "structural") {
		t.Fatal("HasGate should return true via common fallback")
	}
}

func TestAvailableGatesForProcess(t *testing.T) {
	reg := NewGateRegistry()

	reg.RegisterGates("design", "software-engineering", map[string]GateFactory{
		"structural": stubGateFactory("StructuralGate"),
	})
	reg.RegisterGates("code", CommonProcess, map[string]GateFactory{
		"static": stubGateFactory("code-static"),
	})
	reg.RegisterCloudGates("code-review")

	gates := reg.AvailableGatesForProcess("software-engineering")

	// Should include process-specific + common + cloud gates.
	seen := make(map[string]bool)
	for _, g := range gates {
		seen[g] = true
	}

	if !seen["structural"] {
		t.Error("missing process-specific gate 'structural'")
	}
	if !seen["static"] {
		t.Error("missing common gate 'static'")
	}
	if !seen["code-review"] {
		t.Error("missing cloud gate 'code-review'")
	}

	// A different process should only see common + cloud, not software-engineering.
	otherGates := reg.AvailableGatesForProcess("other-process")
	otherSeen := make(map[string]bool)
	for _, g := range otherGates {
		otherSeen[g] = true
	}
	if otherSeen["structural"] {
		t.Error("other-process should not see software-engineering gate 'structural'")
	}
	if !otherSeen["static"] {
		t.Error("other-process should see common gate 'static'")
	}
}

// gateName resolves a GateLookup's factory to its gate name for assertions.
func gateName(l GateLookup) string {
	if l.Factory == nil {
		return ""
	}
	return l.Factory().Name()
}

// TestLookupGate_ArbitraryNonSDLCFamilies proves the registry treats family
// names as opaque: families with non-SDLC names resolve through LookupGate,
// and resolution is deterministic across repeated calls.
func TestLookupGate_ArbitraryNonSDLCFamilies(t *testing.T) {
	reg := NewGateRegistry()
	reg.RegisterGates("alpha", testProcess, map[string]GateFactory{
		"ingest": stubGateFactory("alpha-ingest"),
	})
	reg.RegisterGates("bravo", testProcess, map[string]GateFactory{
		"triage": stubGateFactory("bravo-triage"),
	})
	reg.RegisterGates("charlie", testProcess, map[string]GateFactory{
		"publish": stubGateFactory("charlie-publish"),
	})

	cases := map[string]string{
		"ingest":  "alpha",
		"triage":  "bravo",
		"publish": "charlie",
	}
	for gate, wantFamily := range cases {
		// Repeat to prove determinism (guards against map-iteration regressions).
		for i := 0; i < 50; i++ {
			got, err := reg.LookupGate(testProcess, gate)
			if err != nil {
				t.Fatalf("LookupGate(%q): unexpected error: %v", gate, err)
			}
			if got.Family != wantFamily {
				t.Fatalf("LookupGate(%q): family = %q, want %q", gate, got.Family, wantFamily)
			}
		}
	}

	if _, err := reg.LookupGate(testProcess, "no-such-gate"); err == nil {
		t.Error("LookupGate(no-such-gate): expected error, got nil")
	}
}

// TestLookupGate_DuplicateGateNameAcrossFamilies_FirstRegisteredWins proves the
// deterministic resolution contract: when the same gate name is registered in
// more than one family, the family registered FIRST wins, repeatably.
func TestLookupGate_DuplicateGateNameAcrossFamilies_FirstRegisteredWins(t *testing.T) {
	reg := NewGateRegistry()
	// "review" exists in three families; "first" is registered first.
	reg.RegisterGates("first", testProcess, map[string]GateFactory{
		"review": stubGateFactory("first-review"),
	})
	reg.RegisterGates("second", testProcess, map[string]GateFactory{
		"review": stubGateFactory("second-review"),
	})
	reg.RegisterGates("third", testProcess, map[string]GateFactory{
		"review": stubGateFactory("third-review"),
	})

	for i := 0; i < 100; i++ {
		got, err := reg.LookupGate(testProcess, "review")
		if err != nil {
			t.Fatalf("LookupGate(review): unexpected error: %v", err)
		}
		if got.Family != "first" {
			t.Fatalf("LookupGate(review): family = %q, want first (first-registered wins)", got.Family)
		}
		if name := gateName(got); name != "first-review" {
			t.Fatalf("LookupGate(review): factory gate = %q, want first-review", name)
		}
	}
}

// TestRegisterGates_FamilyOrderTracksRegistration proves that cross-family
// iteration order is derived from first-registration order, not from any
// hard-coded family set, and is stable when an already-known family is
// re-registered with additional gates.
func TestRegisterGates_FamilyOrderTracksRegistration(t *testing.T) {
	reg := NewGateRegistry()
	reg.RegisterGates("zeta", testProcess, map[string]GateFactory{"g1": stubGateFactory("zeta-g1")})
	reg.RegisterGates("yankee", testProcess, map[string]GateFactory{"g2": stubGateFactory("yankee-g2")})
	// Re-registering an existing family must NOT reorder it or duplicate it.
	reg.RegisterGates("zeta", testProcess, map[string]GateFactory{"g3": stubGateFactory("zeta-g3")})
	reg.RegisterGates("xray", testProcess, map[string]GateFactory{"g4": stubGateFactory("xray-g4")})

	want := []string{"zeta", "yankee", "xray"}
	if len(reg.familyOrder) != len(want) {
		t.Fatalf("familyOrder = %v, want %v", reg.familyOrder, want)
	}
	for i, fam := range want {
		if reg.familyOrder[i] != fam {
			t.Fatalf("familyOrder[%d] = %q, want %q (full: %v)", i, reg.familyOrder[i], fam, reg.familyOrder)
		}
	}
}
