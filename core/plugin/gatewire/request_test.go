package gatewire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/gatewire"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestRequestFixtures(t *testing.T) {
	for _, name := range []string{"code-review.json", "neutral.json", "static.json"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := gatewire.DecodeRequest(raw)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(decoded)
			if err != nil || !bytes.Equal(encoded, bytes.TrimSpace(raw)) {
				t.Fatalf("fixture drift: %s, error: %v", encoded, err)
			}
		})
	}
}

func TestDecodeRequestPayloadValues(t *testing.T) {
	for _, payload := range []string{`null`, `[]`, `false`, `12`, `"text"`, `{"files":{"A.go":"a","a.go":"b"}}`} {
		t.Run(payload, func(t *testing.T) {
			raw := json.RawMessage(`{"gate_name":"inspect","type":"quality","project_data":` + payload + `}`)
			decoded, err := gatewire.DecodeRequest(raw)
			if err != nil || string(decoded.Payload) != payload ||
				decoded.GateName != "inspect" || decoded.Type != "quality" ||
				decoded.Root != "" || decoded.Focus != "" || decoded.Disputes != nil {
				t.Fatalf("decode = %+v, error: %v", decoded, err)
			}
		})
	}
}

func TestDecodeRequestRefusals(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"null envelope", `null`},
		{"trailing value", `{"gate_name":"g","type":"g","project_data":null} {}`},
		{"missing name", `{"type":"g","project_data":null}`},
		{"blank type", `{"gate_name":"g","type":" ","project_data":null}`},
		{"missing type", `{"gate_name":"g","project_data":null}`},
		{"missing artifact", `{"gate_name":"g","type":"g"}`},
		{"legacy input", `{"gate_name":"g","type":"g","input":{}}`},
		{"both artifact keys", `{"gate_name":"g","type":"g","project_data":{},"input":{}}`},
		{"duplicate name", `{"gate_name":"g","gate_name":"h","type":"g","project_data":null}`},
		{"case alias", `{"gate_name":"g","type":"g","Project_Data":null}`},
		{"wrong root type", `{"gate_name":"g","type":"g","project_data":null,"root":true}`},
		{"null focus", `{"gate_name":"g","type":"g","project_data":null,"focus":null}`},
		{"null review kind", `{"gate_name":"g","type":"g","project_data":null,"review_kind":null}`},
		{"blank review kind", `{"gate_name":"g","type":"g","project_data":null,"review_kind":" "}`},
		{"padded review kind", `{"gate_name":"g","type":"g","project_data":null,"review_kind":" x"}`},
		{"nonstring review kind", `{"gate_name":"g","type":"g","project_data":null,"review_kind":1}`},
		{"duplicate review kind", `{"gate_name":"g","type":"g","project_data":null,"review_kind":"x","review_kind":"x"}`},
		{"review kind case alias", `{"gate_name":"g","type":"g","project_data":null,"Review_Kind":"x"}`},
		{"empty disputes", `{"gate_name":"g","type":"g","project_data":null,"disputes":[]}`},
		{"null disputes", `{"gate_name":"g","type":"g","project_data":null,"disputes":null}`},
		{"null evidence member", `{"gate_name":"g","type":"g","project_data":null,"disputes":[{"finding_ref":"eval/1","claim":"claim","evidence":[{"path":"a.go","line":1,"end_line":null}]}]}`},
		{"bad finding reference", `{"gate_name":"g","type":"g","project_data":null,"disputes":[{"finding_ref":"eval/0","claim":"claim","evidence":[{"path":"a.go","line":1}]}]}`},
		{"missing dependency pin", `{"gate_name":"g","type":"g","project_data":null,"disputes":[{"finding_ref":"eval/1","claim":"claim","evidence":[{"path":"/external/a.go","line":1}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gatewire.DecodeRequest(json.RawMessage(tc.raw))
			var protocol *transport.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" {
				t.Fatalf("want INVALID_PARAMS, got %v", err)
			}
		})
	}
}
