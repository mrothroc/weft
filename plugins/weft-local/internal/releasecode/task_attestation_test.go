package releasecode

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTaskAttestationClosedEnvelope(t *testing.T) {
	var e TaskAttestationV1
	e.Version = 1
	e.Review.Request = &TaskRequest{Version: 1}
	e.Attestation.StaticReviewID = "prerequisite"
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	if _, err := DecodeTaskAttestation(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeTaskEvidence(raw); err == nil {
		t.Fatal("flat decoder accepted envelope")
	}
	for _, bad := range []string{
		strings.Replace(raw, `"task_attestation_version":1`, `"task_attestation_version":2`, 1),
		strings.Replace(raw, `"task_request":`, `"unknown":`, 1),
		`{"review":{},` + raw[1:],
	} {
		if _, err := DecodeTaskAttestation(bad); err == nil {
			t.Fatalf("accepted invalid evidence %s", bad)
		}
	}
}
