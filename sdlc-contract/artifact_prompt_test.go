package sdlccontract

import (
	"os"
	"strings"
	"testing"
)

func TestStockDesignEmitsArtifacts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	data, err := os.ReadFile("workflows/software-engineering.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "weft designs") {
		t.Fatal("stock prompt still runs weft designs")
	}
	for _, name := range []string{"problem_analysis", "proposed_solution", "implementation_plan", "technical_decisions", "testing_strategy", "risk_assessment"} {
		if !strings.Contains(string(data), ".weft/artifacts/"+name+".md") {
			t.Errorf("missing declared output %s", name)
		}
	}
}
