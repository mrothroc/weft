package process

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPromptSectionsSelection(t *testing.T) {
	p := &PromptSections{Version: 1, Sections: []PromptSection{
		{ID: "opening", Text: "first\n"},
		{ID: "conditional", Requires: []PromptRequirement{{Scope: "run", Name: "sample:delivery"}, {Scope: "provider", Component: "policy", Name: "sample:record"}, {Scope: "gate", Names: []string{"inspect", "unused"}, Name: "sample:evidence"}}, Text: "enabled\n", Otherwise: "neutral\n"},
		{ID: "closing", Text: "last\n"},
	}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	full := PromptSupport{Run: []string{"sample:delivery"}, Providers: map[string][]string{"policy": {"sample:record"}}, Gates: map[string][]string{"inspect": {"sample:evidence"}}, BoundGates: []string{"inspect"}}
	if got := p.Select("legacy", full); got != "first\nenabled\nlast\n" {
		t.Fatal(got)
	}
	for _, scope := range []string{"run", "provider", "gate", "binding", "mixed"} {
		t.Run(scope, func(t *testing.T) {
			s := full
			switch scope {
			case "run":
				s.Run = nil
			case "provider":
				s.Providers = nil
			case "gate":
				s.Gates = nil
			case "binding":
				s.BoundGates = nil
			case "mixed":
				s.BoundGates = []string{"inspect", "unused"}
			}
			if got := p.Select("legacy", s); got != "first\nneutral\nlast\n" {
				t.Fatal(got)
			}
		})
	}
	var absent *PromptSections
	if absent.Select("exact legacy\n", PromptSupport{}) != "exact legacy\n" {
		t.Fatal("legacy bytes changed")
	}
}
func TestPromptSectionsInvalidShapes(t *testing.T) {
	good := "version: 1\nsections:\n  - id: sample\n    text: supported\n    requires:\n      - scope: run\n        name: sample:delivery\n"
	var valid PromptSections
	if err := yaml.Unmarshal([]byte(good), &valid); err != nil {
		t.Fatalf("good prompt template failed to parse: %v", err)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("good prompt template failed to validate: %v", err)
	}
	cases := map[string]string{
		"numeric-name":   strings.Replace(good, "name: sample:delivery", "name: 123", 1),
		"null-text":      strings.Replace(good, "text: supported", "text: null", 1),
		"version":        strings.Replace(good, "version: 1", "version: 2", 1),
		"empty":          "version: 1\nsections: []\n",
		"blank":          strings.Replace(good, "id: sample", "id: ''", 1),
		"scope":          strings.Replace(good, "scope: run", "scope: other", 1),
		"selector":       strings.Replace(good, "scope: run", "scope: provider", 1),
		"null":           "version: 1\nsections:\n - id: sample\n   text: supported\n   requires: null\n",
		"unknown":        good + "extra: unsafe\n",
		"duplicate":      "version: 1\nsections:\n - {id: sample, text: one}\n - {id: sample, text: two}\n",
		"mapping":        "version: 1\nsections: {}\n",
		"requirement":    "version: 1\nsections:\n - {id: sample, text: one, requires: [null]}\n",
		"wrong-selector": strings.Replace(good, "name: sample:delivery", "name: sample:delivery\n        component: policy", 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			var p PromptSections
			if err := yaml.Unmarshal([]byte(raw), &p); err == nil {
				t.Fatal("invalid prompt accepted")
			}
		})
	}
}
