package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

func TestDecisionContractCharacterization(t *testing.T) {
	routes := []struct {
		tool   string
		action string
	}{
		{"decisions", "create"},
		{"knowledge", "decide"},
	}

	t.Run("declarations", func(t *testing.T) {
		raw, err := os.ReadFile("../../specs/resource/openapi.yaml")
		if err != nil {
			t.Fatal(err)
		}
		var spec struct {
			Components struct {
				Schemas map[string]struct {
					Required   []string                  `yaml:"required"`
					Properties map[string]map[string]any `yaml:"properties"`
				} `yaml:"schemas"`
			} `yaml:"components"`
		}
		if err := yaml.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		capture := spec.Components.Schemas["CreateDecision"]
		if len(capture.Required) != 0 {
			t.Errorf("neutral OpenAPI CreateDecision has required fields: %v", capture.Required)
		}
		wantNeutral := []string{"alternatives", "description", "kind", "rationale", "source", "subject", "title"}
		if names := slices.Sorted(maps.Keys(capture.Properties)); !slices.Equal(names, wantNeutral) {
			t.Fatalf("neutral OpenAPI properties = %v, want %v", names, wantNeutral)
		}
		for name, property := range capture.Properties {
			if _, exists := property["enum"]; exists {
				t.Errorf("neutral field %s declares an enum", name)
			}
		}

		raw, err = os.ReadFile("schemas/decision-recording.overlay.yaml")
		if err != nil {
			t.Fatal(err)
		}
		var overlay struct {
			Fields map[string]struct {
				From        string  `yaml:"from"`
				Description *string `yaml:"description"`
				Enum        []any   `yaml:"enum"`
			} `yaml:"fields"`
			Required []string `yaml:"required"`
		}
		if err := yaml.Unmarshal(raw, &overlay); err != nil {
			t.Fatal(err)
		}
		wantRequired := []string{"project_id", "title", "rationale", "decided_by"}
		if !slices.Equal(overlay.Required, wantRequired) {
			t.Fatalf("overlay required = %v, want %v", overlay.Required, wantRequired)
		}

		wantTool := append([]string{"action"}, overlay.Required...)
		wantProperties := map[string]any{}
		for name, field := range overlay.Fields {
			neutral := capture.Properties[field.From]
			if neutral == nil {
				t.Fatalf("%s maps to absent neutral field %s", name, field.From)
			}
			property := maps.Clone(neutral)
			if field.Description != nil {
				property["description"] = *field.Description
			}
			if field.Enum != nil {
				property["enum"] = field.Enum
			}
			wantProperties[name] = property
		}
		for _, route := range routes {
			t.Run(route.tool+"."+route.action, func(t *testing.T) {
				full, err := os.ReadFile(filepath.Join("schemas", "full", route.tool+".json"))
				if err != nil {
					t.Fatal(err)
				}
				shipped, err := schemas.Read(route.tool)
				if err != nil {
					t.Fatal(err)
				}
				checkDecisionBranch(t, full, "full", route.action, wantTool, wantProperties)
				checkDecisionBranch(t, shipped, "shipped", route.action, wantTool, wantProperties)
			})
		}
	})

	p := testPlugin(t)
	project, err := p.services.entity.Projects.Create(t.Context(), model.CreateProject{
		Name:        "Decision contract fixture",
		ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	t.Run("typed_services_enforce_recording_fields", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			record func(context.Context, model.CreateDecision) (*model.Decision, error)
		}{
			{"DecisionService.Create", p.services.knowledge.Decisions.Create},
			{"KnowledgeService.Decide", p.services.knowledge.Knowledge.Decide},
		} {
			t.Run(tc.name, func(t *testing.T) {
				input := model.CreateDecision{
					ProjectID: project.ID,
					Title:     tc.name,
					Rationale: "Valid rationale",
					DecidedBy: model.DecidedByAgent,
				}
				for _, field := range []string{"rationale", "decided_by"} {
					for _, value := range []string{"", " \t "} {
						invalid := input
						if field == "rationale" {
							invalid.Rationale = value
						} else {
							invalid.DecidedBy = value
						}
						created, err := tc.record(t.Context(), invalid)
						if created != nil || !errors.Is(err, model.ErrInvalid) ||
							!isMissingFieldRefusal(protocolizeError(err, "decision"), field) {
							t.Errorf("record with %s = %q returned %v, %v, want INVALID_PARAMS naming %s", field, value, created, err, field)
						}
					}
				}
				created, err := tc.record(t.Context(), input)
				if err != nil {
					t.Fatalf("record without type or description: %v", err)
				}
				saved, err := p.services.knowledge.Decisions.Get(t.Context(), created.ID)
				if err != nil {
					t.Fatalf("read decision: %v", err)
				}
				if saved.Title != input.Title || saved.ProjectID != input.ProjectID ||
					saved.Rationale != input.Rationale || saved.DecidedBy != input.DecidedBy ||
					saved.DecisionType != model.DecisionTypeTechnical || saved.Description != "" {
					t.Errorf("unexpected stored decision: %+v", saved)
				}
			})
		}
	})

	t.Run("dispatch_refuses_missing_recording_fields", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.tool+"."+route.action, func(t *testing.T) {
				for _, tc := range []struct {
					name  string
					field string
					value any
				}{
					{name: "missing_rationale", field: "rationale"},
					{name: "empty_rationale", field: "rationale", value: ""},
					{name: "blank_rationale", field: "rationale", value: " \t "},
					{name: "missing_decided_by", field: "decided_by"},
					{name: "blank_decided_by", field: "decided_by", value: " \t "},
					{name: "null_rationale", field: "rationale", value: json.RawMessage("null")},
					{name: "null_decided_by", field: "decided_by", value: json.RawMessage("null")},
					{name: "invalid_decided_by", field: "decided_by", value: "unknown"},
					{name: "invalid_type", field: "type", value: "unknown"},
				} {
					t.Run(tc.name, func(t *testing.T) {
						args := map[string]any{
							"action":     route.action,
							"project_id": project.ID,
							"title":      "Decision contract dispatch fixture",
							"rationale":  "Valid rationale",
							"decided_by": "agent",
						}
						if tc.value == nil {
							delete(args, tc.field)
						} else {
							args[tc.field] = tc.value
						}
						_, err := p.HandleRequest(t.Context(), route.tool, mustMarshal(t, args))
						if !isMissingFieldRefusal(err, tc.field) {
							t.Errorf("dispatch error = %v, want INVALID_PARAMS naming %s", err, tc.field)
						}
					})
				}
			})
		}
	})
	decisions, err := p.services.knowledge.Decisions.List(t.Context(), storage.DecisionFilter{ProjectIDs: []string{project.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 2 {
		t.Errorf("stored %d decisions, want only the two valid service writes", len(decisions))
	}
}

func checkDecisionBranch(t *testing.T, raw []byte, source, action string, want []string, wantProperties map[string]any) {
	t.Helper()
	var schema struct {
		OneOf []struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse %s schema: %v", source, err)
	}
	matches := 0
	for _, branch := range schema.OneOf {
		discriminator, _ := branch.Properties["action"].(map[string]any)
		if discriminator["const"] != action {
			continue
		}
		matches++
		if !slices.Equal(branch.Required, want) {
			t.Errorf("%s schema %s required = %v, want %v", source, action, branch.Required, want)
		}
		delete(branch.Properties, "action")
		if !reflect.DeepEqual(branch.Properties, wantProperties) {
			t.Errorf("%s schema %s properties = %v, want %v", source, action, branch.Properties, wantProperties)
		}
	}
	if matches != 1 {
		t.Errorf("%s schema %s branch count = %d, want 1", source, action, matches)
	}
}
