package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestDecodeWorkerGateEvaluationDisputeAcknowledgementGolden(t *testing.T) {
	base := `{"record":{"task_id":"task","gate_name":"code_review","schema_version":1,"outcome":"passed","passed":true`
	for _, tc := range []struct {
		name        string
		member      string
		want        int
		wantErr     string
		wantInvalid bool
	}{
		{name: "absent", member: ``, want: 0},
		{name: "empty", member: `,"dispute_acknowledgements":[]`, want: 0},
		{name: "withdrawn", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed"}]`, want: 1},
		{name: "null", member: `,"dispute_acknowledgements":null`, wantErr: "dispute_acknowledgements", wantInvalid: true},
		{name: "object", member: `,"dispute_acknowledgements":{}`, wantInvalid: true},
		{name: "malformed_entry", member: `,"dispute_acknowledgements":[42]`, wantInvalid: true},
		{name: "unknown_field", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed","extra":true}]`, wantInvalid: true},
		{name: "bad_resolution", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"dismissed","reason":"reviewed"}]`, wantErr: "resolution must be", wantInvalid: true},
		{name: "blank_reason", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"upheld","reason":""}]`, wantErr: "nonblank bounded reason", wantInvalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(base + tc.member + `}}`)
			got, err := DecodeWorkerGateEvaluationParams(raw)
			if tc.wantInvalid {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || (tc.wantErr != "" && !strings.Contains(pe.Message, tc.wantErr)) {
					t.Fatalf("error=%v, want INVALID_PARAMS containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Record.DisputeAcknowledgements) != tc.want {
				t.Fatalf("acknowledgements = %+v, want %d", got.Record.DisputeAcknowledgements, tc.want)
			}
		})
	}
}
