package process

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRevisionRoundsSetting(t *testing.T) {
	for _, value := range []string{"5", "0", "-1", "null", "false", "'5'", "5.5", "999999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			workflow := strings.Replace(executionFixture("{session_affinity: alpha, max_revision_rounds: "+value+"}"), "    executor_action: compose", "    executor_action: compose\n    outputs: [{name: draft, path: .weft/artifacts/draft.md}]\n    artifact_hook: {version: 1, handler: opaque}", 1)
			def, err := ParseProcessYAML([]byte(workflow))
			if value != "5" {
				if err == nil {
					t.Fatal("accepted invalid limit")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := yaml.Marshal(def.States["alpha"])
			if err != nil || !strings.Contains(string(body), "max_revision_rounds: 5") {
				t.Fatalf("setting lost on render: %s %v", body, err)
			}
		})
	}
	if _, err := ParseProcessYAML([]byte(executionFixture("{session_affinity: alpha, max_revision_rounds: 5}"))); err == nil {
		t.Fatal("accepted limit without declared artifacts")
	}
}
