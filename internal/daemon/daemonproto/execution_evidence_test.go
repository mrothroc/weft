package daemonproto

import (
	_ "embed"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

const validEvidenceJSON = `{"version":1,"run_id":"run","execution_id":"execution","lease_generation":"opaque-007","engine":"engine","invocations":[{"stage_id":"work","invocation_id":"launch","successful_completions":0,"failure_code":"zero_completions"}]}`

func TestCompletionEvidenceStrictCompatibility(t *testing.T) {
	type oldComplete struct {
		LeaseToken string `json:"lease_token"`
		Result     struct {
			Success bool `json:"success"`
		} `json:"result"`
	}
	type oldRegister struct {
		Identity struct {
			WorkerID string `json:"worker_id"`
		} `json:"identity"`
	}
	for _, member := range []string{"", `,"completion_evidence":` + validEvidenceJSON, `,"no_change":true`} {
		raw := json.RawMessage(`{"lease_token":"lease","result":{"success":true` + member + `}}`)
		var old oldComplete
		if err := jsonstrict.Decode(raw, &old); (err != nil) != (member != "") {
			t.Fatalf("old Complete decoder for %q: %v", member, err)
		}
		decoded, err := public.DecodeWorkerCompleteParams(raw)
		if err != nil {
			t.Fatalf("new Complete decoder for %q: %v", member, err)
		}
		checkOptionalCompletionMember(t, decoded, "completion_evidence", strings.Contains(member, `"completion_evidence"`))
		checkOptionalCompletionMember(t, decoded, "no_change", strings.Contains(member, `"no_change"`))
	}
	for _, member := range []string{"", `,"completion_evidence_versions":{"engine":[1]}`} {
		raw := json.RawMessage(`{"identity":{"worker_id":"worker"` + member + `}}`)
		var old oldRegister
		if err := jsonstrict.Decode(raw, &old); (err != nil) != (member != "") {
			t.Fatalf("old Register decoder for %q: %v", member, err)
		}
		decoded, err := DecodeWorkerRegisterParams(raw)
		if err != nil {
			t.Fatalf("new Register decoder for %q: %v", member, err)
		}
		checkOptionalCompletionMember(t, decoded, "completion_evidence_versions", member != "")
		if member != "" && !slices.Equal(decoded.Identity.CompletionEvidenceVersions["engine"], []int{1}) {
			t.Fatalf("engine evidence versions were not retained: %+v", decoded.Identity)
		}
	}
	for _, evidence := range []string{
		strings.Replace(validEvidenceJSON, `"successful_completions":0,`, "", 1),
		strings.Replace(validEvidenceJSON, `"work"`, `"`+strings.Repeat("é", 65)+`"`, 1),
		strings.Replace(validEvidenceJSON, `"zero_completions"`, `"unknown"`, 1),
	} {
		if _, err := public.DecodeWorkerCompleteParams(json.RawMessage(`{"lease_token":"lease","result":{"completion_evidence":` + evidence + `}}`)); err == nil {
			t.Fatalf("accepted invalid evidence: %s", evidence)
		}
	}
}

func checkOptionalCompletionMember(t *testing.T, value any, key string, wanted bool) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Contains(string(raw), `"`+key+`":`); got != wanted {
		t.Fatalf("field %q present=%t, want %t: %s", key, got, wanted, raw)
	}
}

type evidenceObjectSchema struct {
	Type                 string                            `json:"type"`
	AdditionalProperties *bool                             `json:"additionalProperties"`
	Required             []string                          `json:"required"`
	Properties           map[string]evidencePropertySchema `json:"properties"`
}

type evidencePropertySchema struct {
	Type      string            `json:"type"`
	MinLength int               `json:"minLength"`
	MaxLength int               `json:"maxLength"`
	MinItems  int               `json:"minItems"`
	MaxItems  int               `json:"maxItems"`
	Minimum   *int64            `json:"minimum"`
	Maximum   *int64            `json:"maximum"`
	Enum      []json.RawMessage `json:"enum"`
	Items     struct {
		Ref string `json:"$ref"`
	} `json:"items"`
}

//go:embed testdata/worker-completion-evidence.schema.json
var receiverCompletionSchema []byte

func TestCompletionEvidenceReceiverGolden(t *testing.T) {
	var fixture struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Components struct {
			Schemas map[string]evidenceObjectSchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(receiverCompletionSchema, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Properties) != 1 || string(fixture.Properties["completion_evidence"]) != `{"$ref": "#/components/schemas/CompletionEvidence"}` {
		t.Fatal("wrong receiver completion_evidence reference")
	}
	var result executor.RunResult
	if err := json.Unmarshal([]byte(`{"completion_evidence":`+validEvidenceJSON+`}`), &result); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(public.WorkerCompleteParams{LeaseToken: "lease", Result: result})
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Result map[string]json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	var requiredGolden, sent map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Result["completion_evidence"], &sent); err != nil {
		t.Fatalf("completion_evidence missing from emitted result: %v", err)
	}
	if err := json.Unmarshal([]byte(validEvidenceJSON), &requiredGolden); err != nil {
		t.Fatal(err)
	}
	evidenceSchema := fixture.Components.Schemas["CompletionEvidence"]
	assertEvidenceSchema(t, evidenceSchema, reflect.TypeFor[executor.ExecutionEvidence](), sent)
	if evidenceSchema.Properties["invocations"].Items.Ref != "#/components/schemas/CompletionEvidenceInvocation" {
		t.Fatal("wrong invocation schema reference")
	}
	var invocations []map[string]json.RawMessage
	if err := json.Unmarshal(sent["invocations"], &invocations); err != nil || len(invocations) != 1 {
		t.Fatalf("invocations=%v, err=%v", invocations, err)
	}
	assertEvidenceSchema(t, fixture.Components.Schemas["CompletionEvidenceInvocation"], reflect.TypeFor[executor.ExecutionEvidenceInvocation](), invocations[0])
	if !reflect.DeepEqual(sent, requiredGolden) {
		t.Fatalf("emitted evidence differs from golden: %s", envelope.Result["completion_evidence"])
	}
}

func assertEvidenceSchema(t *testing.T, schema evidenceObjectSchema, goType reflect.Type, object map[string]json.RawMessage) {
	t.Helper()
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("receiver schema must be a closed object")
	}
	schemaKeys := slices.Sorted(maps.Keys(schema.Properties))
	goKeys := slices.Clone(jsonstrict.KeysOf(goType))
	slices.Sort(goKeys)
	if !slices.Equal(goKeys, schemaKeys) {
		t.Fatalf("Go DTO fields %v differ from receiver schema fields %v", goKeys, schemaKeys)
	}
	var goRequired []string
	for field := range goType.Fields() {
		key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if key != "-" && !slices.Contains(strings.Split(options, ","), "omitempty") {
			goRequired = append(goRequired, key)
		}
	}
	slices.Sort(goRequired)
	schemaRequired := slices.Clone(schema.Required)
	slices.Sort(schemaRequired)
	if !slices.Equal(goRequired, schemaRequired) {
		t.Fatalf("Go required fields %v differ from receiver required fields %v", goRequired, schemaRequired)
	}
	if got := slices.Sorted(maps.Keys(object)); !slices.Equal(got, schemaKeys) {
		t.Fatalf("emitted object fields %v differ from receiver schema fields %v", got, schemaKeys)
	}
	for _, key := range schema.Required {
		if _, ok := object[key]; !ok {
			t.Fatalf("missing required field %q", key)
		}
	}
	for key, raw := range object {
		assertEvidenceProperty(t, key, schema.Properties[key], raw)
	}
}

func assertEvidenceProperty(t *testing.T, key string, schema evidencePropertySchema, raw json.RawMessage) {
	t.Helper()
	if len(schema.Enum) != 0 && !slices.ContainsFunc(schema.Enum, func(value json.RawMessage) bool { return string(value) == string(raw) }) {
		t.Fatalf("%s value %s is outside the schema enum", key, raw)
	}
	switch schema.Type {
	case "string":
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s is not a string: %v", key, err)
		}
		if length := utf8.RuneCountInString(value); length < schema.MinLength || schema.MaxLength > 0 && length > schema.MaxLength {
			t.Fatalf("%s length is outside the schema limits: %d", key, length)
		}
	case "integer":
		var value int64
		if err := json.Unmarshal(raw, &value); err != nil || string(raw) == "null" || schema.Minimum != nil && value < *schema.Minimum || schema.Maximum != nil && value > *schema.Maximum {
			t.Fatalf("%s value %s is outside the schema integer bounds", key, raw)
		}
	case "array":
		var value []json.RawMessage
		if err := json.Unmarshal(raw, &value); err != nil || len(value) < schema.MinItems || schema.MaxItems > 0 && len(value) > schema.MaxItems {
			t.Fatalf("%s array is outside the schema limits: %s", key, raw)
		}
	default:
		t.Fatalf("%s has unexpected schema type %q", key, schema.Type)
	}
}
