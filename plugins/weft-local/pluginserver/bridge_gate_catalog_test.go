package pluginserver

import (
	"os"
	"reflect"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/core/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func TestBuildGateRegistryMatchesCanonicalCatalog(t *testing.T) {
	registry := buildGateRegistry(testGateRootContext(t, t.TempDir()), nil)
	got := make([]string, 0, len(registry))
	for name := range registry {
		got = append(got, name)
	}
	want := make([]string, 0, len(gatecatalog.Entries))
	for _, entry := range gatecatalog.Entries {
		want = append(want, entry.Name)
		if gate := registry[entry.Name]; gate == nil {
			continue
		} else if string(gate.Type()) != entry.Type {
			t.Errorf("gate %q type = %q, catalog = %q", entry.Name, gate.Type(), entry.Type)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registered gates = %v, catalog = %v", got, want)
	}
}

func TestManifestGateInventoryMatchesRuntime(t *testing.T) {
	data, err := os.ReadFile("../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Bundle struct {
			Gates []struct {
				EvaluationTimeout        string `yaml:"evaluation_timeout"`
				ValidateEvaluationPolicy bool   `yaml:"validate_evaluation_policy"`
				Name                     string
				Type                     string
				WorkerContext            *process.WorkerContextSupport `yaml:"worker_context"`
			}
		}
	}
	if err = yaml.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	registry := buildGateRegistry(testGateRootContext(t, t.TempDir()), nil)
	if len(manifest.Bundle.Gates) != len(registry) {
		t.Fatalf("manifest=%d runtime=%d", len(manifest.Bundle.Gates), len(registry))
	}
	seen := map[string]bool{}
	for _, entry := range manifest.Bundle.Gates {
		if seen[entry.Name] {
			t.Fatalf("duplicate %s", entry.Name)
		}
		seen[entry.Name] = true
		gate := registry[entry.Name]
		if gate == nil || string(gate.Type()) != entry.Type {
			t.Fatalf("manifest declaration %+v differs from runtime", entry)
		}
		for _, canonical := range gatecatalog.Entries {
			if canonical.Name != entry.Name {
				continue
			}
			wantLimit := ""
			if canonical.EvaluationTimeout != 0 {
				wantLimit = canonical.EvaluationTimeout.String()
			}
			if entry.EvaluationTimeout != wantLimit || entry.ValidateEvaluationPolicy != canonical.ValidateEvaluationPolicy {
				t.Fatalf("gate budget drift for %q: %+v", entry.Name, entry)
			}
			if entry.WorkerContext == nil || *entry.WorkerContext != *canonical.WorkerContext {
				t.Fatalf("manifest worker context for %s differs from catalog: %+v", entry.Name, entry.WorkerContext)
			}
		}
	}
}

func testGateRootContext(t *testing.T, root string) *weftlocal.DaemonCapabilities {
	t.Helper()
	plugin, err := weftlocal.New("", weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	return plugin.DaemonCapabilities()
}
