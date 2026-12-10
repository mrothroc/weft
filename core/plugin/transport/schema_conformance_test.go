// This file is a lightweight guard against drift between the stdio wire schemas
// and the hand-written transport structs. It is the cheap alternative to full
// wire-type code generation: rather than generating the structs, it asserts the
// hand-maintained structs still agree with the JSON Schemas. See PR #845, which
// corrected the false "Code generated" header on the hand-maintained alias file
// (core/plugin/protocol_aliases.go).
package transport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// Exclusions from the strict structural conformance table:
//   - plugin-manifest.json: transport.Manifest is an intentional hand-picked
//     wire subset whose canonical Go type is core/plugin.Manifest and canonical
//     schema is plugin-manifest.json; it additionally renames/splits entry_point
//     into binary+endpoint for transport spawn needs, so it is deliberately not a
//     structural match.
//   - registry-index.json: not a stdio wire-message type.

func TestWireSchemaConformance(t *testing.T) {
	schemasDir := schemaConformanceSchemasDir(t)

	pairs := []struct {
		schemaFile string
		goType     reflect.Type
	}{
		{schemaFile: "message_envelope.json", goType: reflect.TypeOf(MessageEnvelope{})},
		{schemaFile: "init.json", goType: reflect.TypeOf(InitMessage{})},
		{schemaFile: "init_response.json", goType: reflect.TypeOf(InitResponse{})},
		{schemaFile: "request.json", goType: reflect.TypeOf(requestWithExecutionCredential{})},
		{schemaFile: "response.json", goType: reflect.TypeOf(Response{})},
		{schemaFile: "progress.json", goType: reflect.TypeOf(Progress{})},
		{schemaFile: "shutdown.json", goType: reflect.TypeOf(ShutdownMessage{})},
		{schemaFile: "protocol_error.json", goType: reflect.TypeOf(ProtocolError{})},
	}

	for _, pair := range pairs {
		t.Run(pair.schemaFile, func(t *testing.T) {
			schema := readWireSchema(t, schemasDir, pair.schemaFile)
			properties := schemaProperties(t, pair.schemaFile, schema)
			required := schemaRequired(t, pair.schemaFile, schema)
			fields := jsonStructFields(t, pair.goType)

			schemaNames := sortedMapKeys(properties)
			structNames := sortedMapKeys(fields)
			if !reflect.DeepEqual(schemaNames, structNames) {
				t.Fatalf(
					"json field mismatch: schema-only=%v struct-only=%v",
					sortedDifference(schemaNames, structNames),
					sortedDifference(structNames, schemaNames),
				)
			}

			var requiredOmitempty []string
			var optionalWithoutOmitempty []string
			for _, name := range schemaNames {
				if required[name] {
					if fields[name].omitempty {
						requiredOmitempty = append(requiredOmitempty, name)
					}
					continue
				}
				if !fields[name].omitempty {
					optionalWithoutOmitempty = append(optionalWithoutOmitempty, name)
				}
			}
			if len(requiredOmitempty) > 0 || len(optionalWithoutOmitempty) > 0 {
				sort.Strings(requiredOmitempty)
				sort.Strings(optionalWithoutOmitempty)
				t.Fatalf(
					"required/optional mismatch: required-with-omitempty=%v optional-without-omitempty=%v",
					requiredOmitempty,
					optionalWithoutOmitempty,
				)
			}
		})
	}
}

func TestWireSchemaAdditionalPropertiesContract(t *testing.T) {
	schemasDir := schemaConformanceSchemasDir(t)

	// encoding/json ignores unknown fields at decode time regardless of this
	// setting, so this guards the schema's declared contract rather than Go
	// decode behavior. Object schemas count as open.
	expectedOpen := map[string]bool{
		"message_envelope.json": true,
		"init.json":             false,
		"init_response.json":    false,
		"request.json":          false,
		"response.json":         false,
		"progress.json":         false,
		"shutdown.json":         false,
		"protocol_error.json":   false,
	}

	for schemaFile, wantOpen := range expectedOpen {
		t.Run(schemaFile, func(t *testing.T) {
			schema := readWireSchema(t, schemasDir, schemaFile)
			gotOpen := schemaAdditionalPropertiesOpen(t, schemaFile, schema)
			if gotOpen != wantOpen {
				t.Fatalf("additionalProperties open=%v, want %v", gotOpen, wantOpen)
			}
		})
	}
}

type jsonStructField struct {
	omitempty bool
}

func schemaConformanceSchemasDir(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// The wire schemas live in the repo-root specs/ tree, which is outside the
	// core module. In the monorepo (and CI) that tree is always present, so this
	// guard runs. In a standalone core-only checkout — where core is consumed as
	// its own module and specs/ is absent — there is nothing to check against, so
	// skip rather than fail. Any error other than a missing directory is a real
	// problem and is surfaced.
	dir := filepath.Join(filepath.Dir(file), "../../../specs/plugin/schemas")
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("wire schemas not present at %s (standalone core checkout); nothing to conform against", dir)
		}
		t.Fatalf("stat schemas dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("schemas path %s is not a directory", dir)
	}
	return dir
}

func readWireSchema(t *testing.T, schemasDir, schemaFile string) map[string]any {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(schemasDir, schemaFile))
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}

	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse schema JSON: %v", err)
	}
	return schema
}

func schemaProperties(t *testing.T, schemaFile string, schema map[string]any) map[string]any {
	t.Helper()

	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("%s: properties is not an object", schemaFile)
	}
	return properties
}

func schemaRequired(t *testing.T, schemaFile string, schema map[string]any) map[string]bool {
	t.Helper()

	requiredValues, ok := schema["required"].([]any)
	if !ok {
		t.Fatalf("%s: required is not an array", schemaFile)
	}

	required := make(map[string]bool, len(requiredValues))
	for _, value := range requiredValues {
		name, ok := value.(string)
		if !ok {
			t.Fatalf("%s: required contains a non-string value", schemaFile)
		}
		required[name] = true
	}
	return required
}

func schemaAdditionalPropertiesOpen(t *testing.T, schemaFile string, schema map[string]any) bool {
	t.Helper()

	value, ok := schema["additionalProperties"]
	if !ok {
		t.Fatalf("%s: additionalProperties is missing", schemaFile)
	}

	switch typed := value.(type) {
	case bool:
		return typed
	case map[string]any:
		return true
	default:
		t.Fatalf("%s: additionalProperties has unexpected type %T", schemaFile, value)
		return false
	}
}

func jsonStructFields(t *testing.T, typ reflect.Type) map[string]jsonStructField {
	t.Helper()

	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s is not a struct", typ)
	}

	fields := make(map[string]jsonStructField, typ.NumField())
	for _, field := range reflect.VisibleFields(typ) {
		if !field.IsExported() {
			continue
		}

		tag := field.Tag.Get("json")
		if tag == "-" || field.Anonymous && tag == "" {
			continue
		}

		jsonName, options, _ := strings.Cut(tag, ",")
		if jsonName == "" {
			jsonName = field.Name
		}
		fields[jsonName] = jsonStructField{
			omitempty: hasJSONTagOption(options, "omitempty"),
		}
	}
	return fields
}

func hasJSONTagOption(options, target string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if option == target {
			return true
		}
	}
	return false
}

func sortedMapKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedDifference(left, right []string) []string {
	rightSet := make(map[string]bool, len(right))
	for _, name := range right {
		rightSet[name] = true
	}

	var diff []string
	for _, name := range left {
		if !rightSet[name] {
			diff = append(diff, name)
		}
	}
	sort.Strings(diff)
	return diff
}

func TestWireSchemaExecutionCredential(t *testing.T) {
	const file = "request.json"
	schema := readWireSchema(t, schemaConformanceSchemasDir(t), file)
	property, ok := schemaProperties(t, file, schema)["execution_credential"].(map[string]any)
	if !ok || property["type"] != "object" || schemaRequired(t, file, schema)["execution_credential"] || schemaAdditionalPropertiesOpen(t, file, property) {
		t.Fatal("execution credential must be an optional closed object")
	}
	properties := schemaProperties(t, file, property)
	required := schemaRequired(t, file, property)
	if len(properties) != 2 || len(required) != 2 || !required["task_id"] || !required["token"] {
		t.Fatal("expected exactly task_id and token")
	}
	taskID, ok := properties["task_id"].(map[string]any)
	if !ok || taskID["type"] != "string" || taskID["minLength"] != float64(1) {
		t.Fatal("task_id must be a nonempty string")
	}
	token, ok := properties["token"].(map[string]any)
	if !ok || token["type"] != "string" || token["pattern"] != "^[A-Za-z0-9._-]{8,8192}$" {
		t.Fatal("token schema differs from wire contract")
	}
}
