package plugin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestWorkerContextManifestValidation(t *testing.T) {
	for _, decl := range []string{`{"supported":false,"reason":"x","binding_validation":"true"}`, `{"supported":false,"reason":"x","binding_validation":null}`, `{"supported":true,"binding_validation":true}`, `{}`, `null`, `{"supported":null}`, `{"supported":"false"}`, `{"supported":false}`, `{"supported":false,"reason":" "}`, `{"supported":false,"reason":42}`} {
		t.Run(decl, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(`{"name":"fixture","version":"1","entry_point":"fixture","bundle":{"gates":[{"name":"inspect","worker_context":%s}]}}`, decl))
			if _, err := ParsePackageManifest(raw); err == nil {
				t.Fatal("malformed explicit worker_context accepted")
			}
			yamlRaw := []byte(fmt.Sprintf("name: fixture\nversion: '1'\ntransport: stdio\nbinary: fixture\nbundle:\n  gates:\n    - name: inspect\n      worker_context: %s\n", decl))
			if _, err := ParseManifest(yamlRaw); err == nil {
				t.Fatal("malformed YAML worker_context accepted")
			}

		})
	}
	for _, decl := range []string{`{"supported":false,"reason":"x","binding_validation":true}`, `{"supported":true}`, `{"supported":false,"reason":"requires caller document"}`} {
		raw := []byte(fmt.Sprintf("name: fixture\nversion: '1'\ntransport: stdio\nbinary: fixture\nbundle:\n  gates:\n    - name: inspect\n      worker_context: %s\n", decl))
		if _, err := ParseManifest(raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkerContextManifestRoundTrip(t *testing.T) {
	raw := []byte(`{"name":"fixture","version":"1","entry_point":"fixture","bundle":{"gates":[{"name":"inspect","worker_context":{"supported":false,"reason":"requires caller document","binding_validation":true}}]}}`)
	parsed, err := ParsePackageManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	declaration := parsed.ToManifest().Bundle.Gates[0]
	if declaration.WorkerContext == nil || declaration.WorkerContext.Supported || declaration.WorkerContext.Reason != "requires caller document" {
		t.Fatalf("lost capability in package conversion: %+v", declaration)
	}
	encoded, err := json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	var decoded BundleGate
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"binding_validation":true`) || decoded.WorkerContext == nil || *decoded.WorkerContext != *declaration.WorkerContext {
		t.Fatal("lost declaration on JSON round trip")
	}
	legacy, err := ParsePackageManifest([]byte(`{"name":"fixture","version":"1","entry_point":"fixture","bundle":{"gates":[{"name":"inspect"}]}}`))
	if err != nil || legacy.Bundle.Gates[0].WorkerContext != nil {
		t.Fatalf("legacy declaration changed: %v", err)
	}
}
