package plugin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLeaseRootMessageContract(t *testing.T) {
	const synthetic = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	query := LeaseRootQuery{Context: LeaseRootContext{Version: 1, Reference: synthetic, HostIncarnation: synthetic, Audience: "fixture", LeaseRootCorrelation: LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"}}, Root: "/tmp", Nonce: synthetic}
	encoded, err := EncodeLeaseRootMessage(synthetic, "request", query)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Payload json.RawMessage `json:"payload"`
		MAC     string          `json:"mac"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	// Golden MAC pins the exact v1 JSON spelling, field order, direction and
	// domain separation, independently of the decoder's implementation.
	if wire.MAC != "RJdD120lELODxah25dwYec6vrXIMZ4iQQCvjpN6D1OY" {
		t.Fatal("lease-root v1 wire bytes changed")
	}
	var decoded LeaseRootQuery
	if err := DecodeLeaseRootMessage(encoded, synthetic, "request", &decoded); err != nil || decoded != query {
		t.Fatalf("round trip: %v", err)
	}
	if err := DecodeLeaseRootMessage(encoded, synthetic, "response", &decoded); err == nil {
		t.Fatal("direction replay accepted")
	}
	changed := strings.Replace(string(encoded), `"root":"/tmp"`, `"root":"/arbitrary"`, 1)
	if changed == string(encoded) {
		t.Fatal("mutation did not alter wire")
	}
	if err := DecodeLeaseRootMessage([]byte(changed), synthetic, "request", &decoded); err == nil {
		t.Fatal("forged root authenticated")
	}
	if _, err := DecodeLeaseRootContext([]byte(`null`)); err == nil {
		t.Fatal("null context accepted")
	}
}

func TestPrivateAdhocLeaseRootCorrelation(t *testing.T) {
	c := LeaseRootCorrelation{RunID: "run", ExecutionID: "execution"}
	if c.Valid() {
		t.Fatal("missing task accepted")
	}
	c.Taskless = true
	if !c.Valid() {
		t.Fatal("taskless run refused")
	}
	c.TaskID = "task"
	if c.Valid() {
		t.Fatal("ambiguous binding accepted")
	}
}
