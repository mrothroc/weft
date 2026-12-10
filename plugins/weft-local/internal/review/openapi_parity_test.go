package review_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// This guard checks property names and serialization requiredness, not type
// shapes, descriptions or decode-time presence. Required means the JSON tag
// has no omission option.
type openAPIObjectSchema struct {
	Enum       []string                          `yaml:"enum"`
	Required   []string                          `yaml:"required"`
	Properties map[string]map[string]interface{} `yaml:"properties"`
}

type gateOpenAPISchema struct {
	Components struct {
		Schemas map[string]openAPIObjectSchema `yaml:"schemas"`
	} `yaml:"components"`
}

func loadGateOpenAPI(t *testing.T) gateOpenAPISchema {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", ".."))
	specPath := filepath.Join(repoRoot, "specs", "gate", "openapi.yaml")
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read %s: %v", specPath, err)
	}
	var doc gateOpenAPISchema
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("yaml.Unmarshal %s: %v", specPath, err)
	}
	return doc
}

func goJSONTagSet(typ reflect.Type) (all, required map[string]bool) {
	all, required = map[string]bool{}, map[string]bool{}
	for _, name := range jsonstrict.KeysOf(typ) {
		all[name], required[name] = true, true
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		parts := strings.Split(field.Tag.Get("json"), ",")
		name := parts[0]
		if name == "" {
			name = field.Name
		}
		if slices.Contains(parts[1:], "omitempty") || slices.Contains(parts[1:], "omitzero") {
			delete(required, name)
		}
	}
	return all, required
}

func TestOpenAPIParity(t *testing.T) {
	doc := loadGateOpenAPI(t)
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"Finding", reflect.TypeFor[review.Finding]()},
		{"Result", reflect.TypeFor[review.ReviewResult]()},
		{"Usage", reflect.TypeFor[review.Usage]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			schema := doc.Components.Schemas[tc.schema]
			if len(schema.Properties) == 0 {
				t.Fatalf("OpenAPI %s has no properties", tc.schema)
			}
			goAll, goRequired := goJSONTagSet(tc.typ)
			specRequired := map[string]bool{}
			for _, name := range schema.Required {
				specRequired[name] = true
				if _, ok := schema.Properties[name]; !ok {
					t.Errorf("OpenAPI %s required property %q is not declared", tc.schema, name)
				}
			}
			for name := range goAll {
				if _, ok := schema.Properties[name]; !ok {
					t.Errorf("%s has json field %q with no matching OpenAPI property", tc.typ, name)
				}
			}
			for name := range schema.Properties {
				if !goAll[name] {
					t.Errorf("OpenAPI %s property %q is absent from %s", tc.schema, name, tc.typ)
					continue
				}
				if specRequired[name] != goRequired[name] {
					t.Errorf("%s.%s requiredness differs: spec required=%v Go required=%v", tc.schema, name, specRequired[name], goRequired[name])
				}
			}
		})
	}
}

func TestOpenAPIFindingParity_SentinelFieldsPresent(t *testing.T) {
	schema := loadGateOpenAPI(t).Components.Schemas["Finding"]
	for _, name := range []string{"action_class", "task_id"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("specs/gate/openapi.yaml: Finding schema is missing %q property", name)
		}
	}
}

// Read the canonical declarations so adding a Go disposition cannot silently
// escape a copied test list. These declarations use explicit string literals.
func goDispositionValues(t *testing.T) []string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(thisFile), "score.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]bool{}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if !strings.HasPrefix(name.Name, "Disposition") {
					continue
				}
				if len(value.Values) != len(value.Names) {
					t.Fatalf("%s must have an explicit string value", name.Name)
				}
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatalf("%s must have a string literal value", name.Name)
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				values[text] = true
			}
		}
	}
	if len(values) == 0 {
		t.Fatal("no disposition constants found")
	}
	var result []string
	for value := range values {
		result = append(result, value)
	}
	slices.Sort(result)
	return result
}

type unjudgedSchemaGate struct{ fakeGate }

func (*unjudgedSchemaGate) DeclaredCategories() []string { return nil }
func (*unjudgedSchemaGate) ReasonFor(string) string      { return "" }

// There is no schema-validator dependency. This fallback checks the exact
// disposition enum referenced by Result, including real serialized pipeline
// output and its required findings array. It does not claim full JSON-schema
// validation or Finding enum parity.
func TestOpenAPIResultDispositions(t *testing.T) {
	doc := loadGateOpenAPI(t)
	resultSchema := doc.Components.Schemas["Result"]
	findingsSchema := resultSchema.Properties["findings"]
	if !slices.Contains(resultSchema.Required, "findings") || findingsSchema["type"] != "array" || findingsSchema["nullable"] == true {
		t.Fatal("Result.findings must remain a required non-null array")
	}
	ref, ok := doc.Components.Schemas["Result"].Properties["disposition"]["$ref"].(string)
	const prefix = "#/components/schemas/"
	if !ok || !strings.HasPrefix(ref, prefix) {
		t.Fatalf("Result.disposition has no local schema reference: %q", ref)
	}
	specValues := slices.Clone(doc.Components.Schemas[strings.TrimPrefix(ref, prefix)].Enum)
	if len(specValues) == 0 {
		t.Fatal("Result.disposition schema has no enum")
	}
	slices.Sort(specValues)
	goValues := goDispositionValues(t)
	if !slices.Equal(specValues, goValues) {
		t.Errorf("Result.disposition enum = %v, canonical Go dispositions = %v", specValues, goValues)
	}
	observed := map[string]bool{}
	for _, tc := range []struct {
		name   string
		gate   review.Gate[struct{}]
		want   string
		unable bool
	}{
		{"approved", &fakeGate{name: "approved"}, review.DispositionApproved, false},
		{"needs_revision", &fakeGate{name: "rejected", findings: []review.Finding{{Severity: "CRITICAL", Category: "Quality", Message: "failure"}}}, review.DispositionNeedsRevision, false},
		{"unable_to_evaluate", &unjudgedSchemaGate{fakeGate{name: "unjudged"}}, review.DispositionUnableToEvaluate, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pipeline := review.NewPipeline("local", []review.Dimension{{Name: "Quality", Weight: 1}}, 70, tc.gate)
			result, err := pipeline.Run(context.Background(), struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Disposition != tc.want || result.UnableToEvaluate != tc.unable {
				t.Fatalf("pipeline result = %+v, want disposition %s, inability %v", result, tc.want, tc.unable)
			}
			if result.Findings == nil {
				t.Error("Pipeline.Run must initialize its findings slice")
			}
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			findings, ok := wire["findings"].([]any)
			if !ok {
				t.Errorf("serialized Result.findings must be a non-null array: %s", raw)
			} else if len(findings) != len(result.Findings) {
				t.Errorf("serialized Result.findings lost findings: %s", raw)
			}
			disposition, ok := wire["disposition"].(string)
			if !ok || disposition != tc.want || (wire["unable_to_evaluate"] == true) != tc.unable {
				t.Fatalf("serialized pipeline result lost its verdict: %s", raw)
			}
			observed[disposition] = true
			if !slices.Contains(specValues, disposition) {
				t.Errorf("serialized Result.disposition %q is outside referenced enum %v: %s", disposition, specValues, raw)
			}
		})
	}
	for _, value := range goValues {
		if !observed[value] {
			t.Errorf("canonical disposition %q has no serialized pipeline control", value)
		}
	}
}

func TestOpenAPIGateRequestDisputeIsAdditive(t *testing.T) {
	schemas := loadGateOpenAPI(t).Components.Schemas
	request := schemas["GateRequest"]
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"artifact":"review input","gate_config":{"gate_name":"fixture_review"}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, key := range request.Required {
		if _, ok := legacy[key]; !ok {
			t.Errorf("legacy request lacks newly required property %q", key)
		}
	}
	if !slices.Equal(request.Required, []string{"artifact", "gate_config"}) ||
		request.Properties["gate_config"]["$ref"] != "#/components/schemas/GateConfig" ||
		schemas["GateConfig"].Properties["gate_name"]["type"] != "string" {
		t.Fatal("legacy request contract changed")
	}
	if variants, _ := request.Properties["artifact"]["oneOf"].([]any); !slices.ContainsFunc(variants, func(option any) bool {
		schema, _ := option.(map[string]any)
		return schema["type"] == "string"
	}) {
		t.Fatal("legacy string artifact no longer validates")
	}
	disputes := request.Properties["disputes"]
	items, _ := disputes["items"].(map[string]any)
	if disputes["type"] != "array" || items["$ref"] != "#/components/schemas/GateDispute" {
		t.Fatal("missing optional disputes array on GateRequest")
	}
	item := schemas["GateDispute"]
	for _, key := range []string{"finding_ref", "claim", "evidence"} {
		if _, ok := item.Properties[key]; !ok || !slices.Contains(item.Required, key) {
			t.Errorf("augmented fixture dispute must declare and require %q", key)
		}
	}
}
