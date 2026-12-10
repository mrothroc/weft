package plugins

import (
	"errors"
	"io/fs"
	"testing"

	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func TestReadBuiltinFile_LifecyclePathsRouteToContract(t *testing.T) {
	cases := []struct {
		path string
		name string
	}{
		{"weft-local/workflows/software-engineering.yaml", "software-engineering"},
		{"weft-local/workflows/design-lifecycle.yaml", "design-lifecycle"},
		{"weft-local/workflows/release-lifecycle.yaml", "release-lifecycle"},
		{"weft-local/workflows/escalation-lifecycle.yaml", "escalation-lifecycle"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			viaOverlay, err := ReadBuiltinFile(tc.path)
			if err != nil {
				t.Fatalf("ReadBuiltinFile(%q) returned error: %v", tc.path, err)
			}
			viaContract, err := sdlccontract.Read(tc.name)
			if err != nil {
				t.Fatalf("sdlccontract.Read(%q) returned error: %v", tc.name, err)
			}
			if string(viaOverlay) != string(viaContract) {
				t.Fatalf("overlay returned %d bytes, contract returned %d bytes — must be byte-equal", len(viaOverlay), len(viaContract))
			}
		})
	}
}

// TestDocsOverlay_IsDerivedFromContract pins the package-level docsOverlay to
// sdlc-contract: it must hold exactly one entry per DocNames() topic and nothing
// else, so a hand-added or hand-removed entry cannot survive.
func TestDocsOverlay_IsDerivedFromContract(t *testing.T) {
	want := buildDocsOverlay(sdlccontract.DocNames())
	if len(docsOverlay) != len(want) {
		t.Fatalf("docsOverlay has %d entries, want %d", len(docsOverlay), len(want))
	}
	for path, name := range want {
		if got, ok := docsOverlay[path]; !ok || got != name {
			t.Errorf("docsOverlay[%q] = %q, %t; want %q, true", path, got, ok, name)
		}
	}
}

// TestBuildDocsOverlay_NewContractDocFlowsThroughWithoutOverlayEdit simulates a
// topic being added to sdlc-contract and asserts the overlay picks it up purely
// from the topic list, with the existing topics untouched.
func TestBuildDocsOverlay_NewContractDocFlowsThroughWithoutOverlayEdit(t *testing.T) {
	existingNames := sdlccontract.DocNames()
	names := append(append([]string(nil), existingNames...), "brand-new-shared-topic")
	overlay := buildDocsOverlay(names)

	if got := overlay["weft-local/docs/brand-new-shared-topic.md"]; got != "brand-new-shared-topic" {
		t.Fatalf("new contract doc maps to %q, want %q", got, "brand-new-shared-topic")
	}
	for _, name := range existingNames {
		path := "weft-local/docs/" + name + ".md"
		if got := overlay[path]; got != name {
			t.Errorf("existing contract doc %q maps to %q, want %q", path, got, name)
		}
	}
	// This proves that adding a contract doc requires no edit to overlay.go.
}

// TestReadBuiltinFile_SharedDocsRouteToContract guards byte-identical,
// non-empty routing and requires the weft-local manifest to declare every
// shared topic. Routing is tautological by construction once docsOverlay is
// derived from DocNames, while the manifest remains a genuinely manual step.
func TestReadBuiltinFile_SharedDocsRouteToContract(t *testing.T) {
	manifest, err := ReadBuiltinFile("weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("ReadBuiltinFile(weft-local/plugin.yaml) returned error: %v", err)
	}

	for _, name := range sdlccontract.DocNames() {
		path := "weft-local/docs/" + name + ".md"
		t.Run(path, func(t *testing.T) {
			viaOverlay, err := ReadBuiltinFile(path)
			if err != nil {
				t.Fatalf("ReadBuiltinFile(%q) returned error: %v", path, err)
			}
			viaContract, err := sdlccontract.ReadDoc(name)
			if err != nil {
				t.Fatalf("sdlccontract.ReadDoc(%q) returned error: %v", name, err)
			}
			if len(viaOverlay) == 0 {
				t.Fatalf("ReadBuiltinFile(%q) returned empty bytes", path)
			}
			if string(viaOverlay) != string(viaContract) {
				t.Fatalf("overlay returned %d bytes, contract returned %d bytes — must be byte-equal", len(viaOverlay), len(viaContract))
			}
			if !contains(manifest, []byte("topic: "+name)) {
				t.Errorf("weft-local/plugin.yaml does not declare topic: %s", name)
			}
			if !contains(manifest, []byte("path: docs/"+name+".md")) {
				t.Errorf("weft-local/plugin.yaml does not declare path: docs/%s.md", name)
			}
		})
	}

	for _, name := range docsOverlay {
		if name == "multi-executor" {
			t.Error("docsOverlay contains local-only topic multi-executor")
		}
	}
}

// TestReadBuiltinFile_LocalOnlyDocsStayLocal verifies the weft-local-only docs
// are NOT routed through sdlc-contract — only the shared SDLC topics are. Only
// multi-executor remains local after the agent/lifecycle topics moved into the
// contract module.
func TestReadBuiltinFile_LocalOnlyDocsStayLocal(t *testing.T) {
	for _, name := range []string{"multi-executor"} {
		t.Run(name, func(t *testing.T) {
			data, err := ReadBuiltinFile("weft-local/docs/" + name + ".md")
			if err != nil {
				t.Fatalf("ReadBuiltinFile(%q) returned error: %v", name, err)
			}
			if len(data) == 0 {
				t.Fatalf("ReadBuiltinFile(%q) returned empty bytes", name)
			}
			if _, err := sdlccontract.ReadDoc(name); err == nil {
				t.Fatalf("sdlc-contract unexpectedly published local-only doc %q — overlay precedence is broken", name)
			}
		})
	}
}

func TestReadBuiltinFile_NonLifecyclePathsFallThrough(t *testing.T) {
	// plugin.yaml manifest is a non-lifecycle asset that lives in BuiltinFS.
	data, err := ReadBuiltinFile("weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("ReadBuiltinFile(weft-local/plugin.yaml) returned error: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("ReadBuiltinFile returned empty bytes for plugin.yaml")
	}
	// Sanity: manifest declares the plugin name.
	if !contains(data, []byte("name: weft-local")) {
		t.Fatalf("plugin.yaml does not declare name: weft-local — got: %s", data)
	}
}

func TestReadBuiltinFile_SimplePipelineStaysLocal(t *testing.T) {
	// simple-pipeline.yaml is weft-local's own non-SDLC pipeline. It must
	// NOT be routed through sdlc-contract (sdlc-contract publishes only the
	// four canonical SDLC lifecycles).
	data, err := ReadBuiltinFile("weft-local/workflows/simple-pipeline.yaml")
	if err != nil {
		t.Fatalf("ReadBuiltinFile returned error for simple-pipeline.yaml: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("ReadBuiltinFile returned empty bytes for simple-pipeline.yaml")
	}
	// Negative check: sdlc-contract must NOT know about simple-pipeline.
	if _, err := sdlccontract.Read("simple-pipeline"); err == nil {
		t.Fatalf("sdlc-contract unexpectedly published simple-pipeline — overlay precedence is broken")
	}
}

func TestReadBuiltinFile_MissingPathReturnsErrNotExist(t *testing.T) {
	_, err := ReadBuiltinFile("weft-local/workflows/does-not-exist.yaml")
	if err == nil {
		t.Fatalf("ReadBuiltinFile returned nil error for missing path")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadBuiltinFile returned %v for missing path, want errors.Is fs.ErrNotExist", err)
	}
}

func TestReadBuiltinFile_BackslashesNormalized(t *testing.T) {
	// BuiltinFS rejects backslashes; the overlay normalizes so Windows-style
	// callers don't accidentally bypass the lifecycle routing.
	data, err := ReadBuiltinFile(`weft-local\workflows\software-engineering.yaml`)
	if err != nil {
		t.Fatalf("ReadBuiltinFile(backslash path) returned error: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("ReadBuiltinFile(backslash path) returned empty bytes")
	}
}

// contains is a local byte-substring helper to avoid importing bytes/strings
// in test code where the standard library equivalent is also available.
func contains(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	if len(needle) > len(haystack) {
		return false
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		match := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
