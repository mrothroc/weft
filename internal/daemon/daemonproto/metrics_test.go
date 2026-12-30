package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestMetricsWire(t *testing.T) {
	for _, raw := range []string{`{}`, `{"since":"7d"}`, `{"project_id":"p","engine":"e"}`, `{"project_id":"p","engine":"e","model":"m:1","gate_name":"g"}`} {
		var p MetricsParams
		if err := DecodeParams([]byte(raw), &p, "metrics"); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(p)
		if err != nil || string(got) != raw {
			t.Errorf("roundtrip %s got %s: %v", raw, got, err)
		}
	}
	for _, raw := range []string{`{"project_id":null}`, `{"project_id":" "}`, `{"engine":""}`, `{"engine":"e","model":"m"}`, `{"gate_name":"g"}`, `{"model":"m","gate_name":"g"}`} {
		var p MetricsParams
		if err := DecodeParams([]byte(raw), &p, "metrics"); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
