package workflows

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// allowedGeneratedGate is the one gate whose dimension block may appear in a
// shipped workflow: it is machine-generated into the contract YAMLs from
// sdlc-contract/workflows/snippets/plan_review_scoring.yaml and guarded by
// sdlc-contract/scoring_parity_test.go, so these guards exempt it rather than
// duplicating that check.
const allowedGeneratedGate = "plan_review"

// GUARD: shipped workflow YAMLs must not hand-list scoring dimension weights.
//
// No production code path reads a value out of the decoded
// core/process.GateConfig.Dimensions: the host validator checks only its shape
// and discards it. The scoring plugin owns scoring policy (weft-local builds
// its pipelines from Go constants and is handed no ProcessDefinition), so a
// weight list in a workflow is an unread claim that silently drifts from the
// constants. It had already drifted: the old design_review list disagreed with
// DesignDimensions, and the old code_review list named dimensions the static
// gate never emits.
func TestContractWorkflows_DeclareNoHandListedScoringDimensions(t *testing.T) {
	for _, name := range sdlccontract.Names() {
		data, err := sdlccontract.Read(name)
		if err != nil {
			t.Fatalf("sdlccontract.Read(%q): %v", name, err)
		}
		gates := decodeGateDimensions(t, name, data)

		// POSITIVE CONTROL: the exempted generated block must be visible, or
		// the guard is blind and its silence about the other gates means nothing.
		if name == "software-engineering" && len(gates[allowedGeneratedGate]) == 0 {
			t.Fatalf("%s: guard cannot see gates.%s dimensions — the instrument is blind", name, allowedGeneratedGate)
		}

		checkNoHandListedDimensions(t, name, gates)
	}
}

// TestPluginWorkflows_DeclareNoHandListedScoringDimensions applies the same
// guard to every workflow YAML shipped as a file of this plugin. These are
// embedded and staged into the bundled package as assets; `weft init` does not
// write them (it writes the sdlc-contract software-engineering lifecycle).
// Every *.yaml in the directory is covered, so a newly added workflow is
// guarded without anyone remembering to list it.
func TestPluginWorkflows_DeclareNoHandListedScoringDimensions(t *testing.T) {
	files, err := filepath.Glob("*.yaml")
	if err != nil {
		t.Fatalf("glob plugin workflows: %v", err)
	}

	visitedDefault := false
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("os.ReadFile(%q): %v", file, err)
		}
		visitedDefault = visitedDefault || file == "default.yaml"
		label := "plugins/weft-local/workflows/" + file
		checkNoHandListedDimensions(t, label, decodeGateDimensions(t, label, data))
	}

	// POSITIVE CONTROL: the glob must reach the known shipped workflow, or a
	// moved directory would make this guard vacuously green.
	if !visitedDefault {
		t.Fatalf("guard did not visit default.yaml (globbed %v) — the instrument is blind", files)
	}
}

// decodeGateDimensions returns each gate's dimension map from raw workflow YAML.
func decodeGateDimensions(t *testing.T, label string, raw []byte) map[string]map[string]float64 {
	t.Helper()
	var doc struct {
		Gates map[string]struct {
			Dimensions map[string]float64 `yaml:"dimensions"`
		} `yaml:"gates"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("yaml.Unmarshal(%s): %v", label, err)
	}
	gates := make(map[string]map[string]float64, len(doc.Gates))
	for name, gate := range doc.Gates {
		gates[name] = gate.Dimensions
	}
	return gates
}

// checkNoHandListedDimensions fails for every gate that declares a non-empty
// dimension map, other than the machine-generated one.
func checkNoHandListedDimensions(t *testing.T, label string, gates map[string]map[string]float64) {
	t.Helper()
	gateNames := make([]string, 0, len(gates))
	for gateName := range gates {
		gateNames = append(gateNames, gateName)
	}
	sort.Strings(gateNames)

	for _, gateName := range gateNames {
		dims := gates[gateName]
		if len(dims) == 0 || gateName == allowedGeneratedGate {
			continue
		}
		t.Errorf(
			"%s: gate %q declares %d hand-listed scoring dimension weight(s) (%s).\n"+
				"No production code reads GateConfig.Dimensions — the active scoring plugin owns scoring policy\n"+
				"and does not read this file, so a weight list here is an unread claim that drifts.\n"+
				"What to do instead: replace the block with `dimensions: {}`. Publish weights only by generating\n"+
				"them from the plugin's Go constants and wiring the generator into `make check`\n"+
				"(see tools/gen-plan-review-scoring for the %q precedent).",
			label, gateName, len(dims), strings.Join(sortedWeights(dims), ", "), allowedGeneratedGate,
		)
	}
}

func sortedWeights(m map[string]float64) []string {
	weights := make([]string, 0, len(m))
	for k, w := range m {
		weights = append(weights, fmt.Sprintf("%s=%g", k, w))
	}
	sort.Strings(weights)
	return weights
}
