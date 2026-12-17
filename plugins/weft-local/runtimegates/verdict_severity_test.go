package runtimegates_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestStockVerdictSeverities(t *testing.T) {
	def, err := process.ParseProcessYAML(workflows.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	s := def.States["design_ready"]
	support := process.PromptSupport{Providers: map[string][]string{"daemon": {"execution:artifact-finding-identity-v1"}}}
	for name, prompt := range map[string]string{
		"fallback": s.PromptTemplate,
		"base":     s.PromptSections.Select(s.PromptTemplate, process.PromptSupport{}),
		"identity": s.PromptSections.Select(s.PromptTemplate, support),
	} {
		const prefix = "Use one of "
		_, tail, found := strings.Cut(prompt, prefix)
		list, _, end := strings.Cut(tail, " for severity.")
		values := strings.Split(list, ", ")
		slices.Sort(values)
		if !found || !end || strings.Count(prompt, prefix) != 1 || !slices.Equal(values, slices.Sorted(maps.Keys(review.SeverityCost))) {
			t.Errorf("%s severity choices %q differ from validator keys %v", name, list, review.SeverityCost)
		}
	}
}
