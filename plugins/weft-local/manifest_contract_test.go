package weftlocal

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/process"
	manifestplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestEmbeddedManifestDeclaresLocalGateTypesWithTypedField(t *testing.T) {
	manifest, err := manifestplugin.ParseManifest(ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest(ManifestYAML): %v", err)
	}

	gates := manifest.Components.Get("gates")
	if gates == nil {
		t.Fatal("manifest missing gates component")
	}

	want := []string{"structural", "static", "generated-client", "completeness", "design-coverage", "build-test"}
	assertContainsAll(t, "components.gates.handles_gate_types", gates.HandlesGateTypes, want)
	assertContainsAll(t, "Manifest.GateTypes()", manifest.GateTypes(), want)

	if len(gates.HandlesGateTypes) == 0 {
		t.Fatal("components.gates.handles_gate_types is empty; typed gate declaration regressed to legacy config.types only")
	}
}

func TestBundledManifestDeclaresComposableReviewer(t *testing.T) {
	manifest, err := manifestplugin.ParseManifest(ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest(ManifestYAML): %v", err)
	}

	gates := manifest.Components.Get("gates")
	if gates == nil {
		t.Fatal("manifest missing gates component")
	}

	var code, reviewer *coreplugin.CapabilityDecl
	for i := range gates.Capabilities {
		switch gates.Capabilities[i].Name {
		case "review:code":
			code = &gates.Capabilities[i]
		case "review:reviewer-v1":
			reviewer = &gates.Capabilities[i]
		}
	}

	if reviewer == nil {
		t.Fatal("gates component missing review:reviewer-v1 capability")
	}
	if !reviewer.Composable {
		t.Error("review:reviewer-v1 must declare composable: true")
	}
	if reviewer.Category != "review" || reviewer.Trust != "local" {
		t.Errorf("review:reviewer-v1 category=%q trust=%q; want review/local", reviewer.Category, reviewer.Trust)
	}
	if reviewer.Label == "" {
		t.Error("review:reviewer-v1 label is empty")
	}

	if code == nil {
		t.Fatal("gates component missing review:code capability")
	}
	if code.Composable {
		t.Error("review:code must stay non-composable")
	}
	if code.Category != "review" || code.Trust != "local" {
		t.Errorf("review:code category=%q trust=%q; want review/local", code.Category, code.Trust)
	}
}

func TestBundledSoftwareEngineeringPlanReviewUsesCloudReviewerSeverityCap(t *testing.T) {
	// software-engineering YAML lives in wefthq.dev/weft/sdlc-contract.
	// Source via the plugin's workflows package, which re-exports
	// the contract bytes so existing call shapes continue to work.
	data, err := workflows.Read("software-engineering")
	if err != nil {
		t.Fatalf("read bundled software-engineering workflow: %v", err)
	}

	def, err := process.ParseProcessYAML(data)
	if err != nil {
		t.Fatalf("ParseProcessYAML(software-engineering): %v", err)
	}

	planReview, ok := def.Gates["plan_review"]
	if !ok {
		t.Fatal("software-engineering workflow missing gates.plan_review")
	}
	if len(planReview.Stochastic) == 0 {
		t.Fatal("gates.plan_review.stochastic is empty; LLM plan reviewer is not wired")
	}
	if planReview.Threshold != 5 {
		t.Fatalf("gates.plan_review.threshold = %v, want 5", planReview.Threshold)
	}
}

func TestReleasesActionsMatchActionCapabilities(t *testing.T) {
	manifest, err := manifestplugin.ParseManifest(ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest(ManifestYAML): %v", err)
	}
	if manifest.Bundle == nil || manifest.Bundle.Metadata == nil {
		t.Fatal("manifest missing bundle.metadata")
	}

	var raw struct {
		Tools []coreplugin.ToolDecl `yaml:"tools"`
	}
	if err := yaml.Unmarshal(ManifestYAML, &raw); err != nil {
		t.Fatalf("unmarshal plugin.yaml tools: %v", err)
	}

	var declared []string
	for _, tool := range raw.Tools {
		if tool.Name == "releases" {
			declared = append([]string(nil), tool.Actions...)
			break
		}
	}
	if declared == nil {
		t.Fatal("manifest missing releases tool")
	}

	var capable []string
	for action := range manifest.Bundle.Metadata.ActionCapabilities {
		if strings.HasPrefix(action, "releases.") {
			capable = append(capable, strings.TrimPrefix(action, "releases."))
		}
	}

	sort.Strings(declared)
	sort.Strings(capable)
	if !reflect.DeepEqual(declared, capable) {
		t.Errorf("releases tool actions = %v; releases action_capabilities = %v", declared, capable)
	}
}

func assertContainsAll(t *testing.T, field string, got, want []string) {
	t.Helper()
	seen := make(map[string]bool, len(got))
	for _, item := range got {
		seen[item] = true
	}
	for _, item := range want {
		if !seen[item] {
			t.Fatalf("%s = %#v, missing %q", field, got, item)
		}
	}
}
