package plugin

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestDecodeGateResultDisputeAcknowledgementGolden(t *testing.T) {
	base := `{"gate_name":"code_review","passed":true`
	for _, tc := range []struct {
		name    string
		member  string
		want    int
		wantErr string
	}{
		{name: "absent", member: ``, want: 0},
		{name: "empty", member: `,"dispute_acknowledgements":[]`, want: 0},
		{name: "withdrawn", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed"}]`, want: 1},
		{name: "upheld", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"upheld","reason":"finding stands"}]`, want: 1},
		{name: "null", member: `,"dispute_acknowledgements":null`, wantErr: "dispute_acknowledgements must be an array"},
		{name: "object", member: `,"dispute_acknowledgements":{}`, wantErr: "dispute_acknowledgements must be an array"},
		{name: "scalar", member: `,"dispute_acknowledgements":42`, wantErr: "dispute_acknowledgements must be an array"},
		{name: "malformed_entry", member: `,"dispute_acknowledgements":[42]`, wantErr: "dispute_acknowledgements must contain valid acknowledgement objects"},
		{name: "unknown_field", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed","extra":true}]`, wantErr: "dispute_acknowledgements must contain valid acknowledgement objects"},
		{name: "bad_resolution", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"dismissed","reason":"reviewed"}]`, wantErr: "resolution must be"},
		{name: "blank_id", member: `,"dispute_acknowledgements":[{"dispute_id":" ","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed"}]`, wantErr: "nonblank dispute_id"},
		{name: "blank_head", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":" ","resolution":"withdrawn","reason":"reviewed"}]`, wantErr: "nonblank reviewed_head"},
		{name: "blank_reason", member: `,"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":""}]`, wantErr: "nonblank bounded reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(base + tc.member + `}`)
			got, err := DecodeGateResult("code_review", "review", raw)
			if tc.wantErr != "" {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.Code != "INVALID_RESULT" || pe.Message == "" {
					t.Fatalf("error=%v, want INVALID_RESULT (%q)", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.DisputeAcknowledgements) != tc.want {
				t.Fatalf("acknowledgements = %+v, want %d", got.DisputeAcknowledgements, tc.want)
			}
		})
	}
}

func TestDecodeGateResultWithRemedy(t *testing.T) {
	raw := []byte(`{"passed":false,"gate_name":"shape","violations":[{"type":"gap","description":"missing","severity":"HIGH","remedy":{"command":"sample inspect","required_authority":"agent"}}],"violation_annotations":[{"index":0}]}`)
	for _, component := range []string{"gates", "review"} {
		r, err := DecodeGateResult("shape", component, raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Violations) != 1 || len(r.ViolationAnnotations) != 1 {
			t.Fatalf("unaligned %+v", r)
		}
		if a := r.Violations[0].Remedy; a == nil || a.Command != "sample inspect" || a.RequiredAuthority != "agent" {
			t.Fatalf("advice %+v", a)
		}
	}
}
