package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	coreresult "wefthq.dev/weft/core/result"
)

func TestDecodeSchedulerGateEvaluationDisputeAcknowledgementGolden(t *testing.T) {
	ack := coreresult.DisputeAcknowledgement{DisputeID: "eval-1/1", ReviewedHead: "head", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "reviewed"}
	for _, tc := range []struct {
		name    string
		acks    []coreresult.DisputeAcknowledgement
		want    int
		wantErr bool
	}{
		{name: "absent", want: 0},
		{name: "empty", acks: []coreresult.DisputeAcknowledgement{}, want: 0},
		{name: "withdrawn", acks: []coreresult.DisputeAcknowledgement{ack}, want: 1},
		{name: "wrong_resolution", acks: []coreresult.DisputeAcknowledgement{{DisputeID: "eval-1/1", ReviewedHead: "head", Resolution: "dismissed", Reason: "reviewed"}}, wantErr: true},
		{name: "blank_reason", acks: []coreresult.DisputeAcknowledgement{{DisputeID: "eval-1/1", ReviewedHead: "head", Resolution: "upheld", Reason: ""}}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(SchedulerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: "task", DisputeAcknowledgements: tc.acks}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeSchedulerGateEvaluationParams(raw)
			if tc.wantErr {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
					t.Fatalf("error=%v, want INVALID_PARAMS", err)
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
	for _, tc := range []struct {
		name   string
		member string
	}{
		{name: "null", member: `"dispute_acknowledgements":null`},
		{name: "object", member: `"dispute_acknowledgements":{}`},
		{name: "malformed_entry", member: `"dispute_acknowledgements":[42]`},
		{name: "unknown_field", member: `"dispute_acknowledgements":[{"dispute_id":"eval-1/1","reviewed_head":"head","resolution":"withdrawn","reason":"reviewed","extra":true}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(SchedulerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: "task"}})
			if err != nil {
				t.Fatal(err)
			}
			raw = bytes.Replace(raw, []byte(`{"record":{`), []byte(`{"record":{`+tc.member+`,`), 1)
			var pe *transport.ProtocolError
			if _, err := DecodeSchedulerGateEvaluationParams(raw); !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
				t.Fatalf("error=%v, want INVALID_PARAMS for %s acknowledgements", err, tc.name)
			}
		})
	}
}
