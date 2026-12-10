package conformancetest

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

//go:embed testdata/process_recovery_vectors.json
var processRecoveryVectors []byte

// RunProcessRecoveryWire checks the shared process-recovery codec vectors.
// Provider authentication and transactional fences need provider fixtures too.
func RunProcessRecoveryWire(t *testing.T) {
	t.Helper()
	var vectors []struct {
		Name          string `json:"name"`
		Decoder       string `json:"decoder"`
		Valid         bool   `json:"valid"`
		Payload       string `json:"payload"`
		ErrorContains string `json:"error_contains"`
	}
	if err := json.Unmarshal(processRecoveryVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing process recovery vectors")
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			raw := json.RawMessage(v.Payload)
			var value any
			var err error
			switch v.Decoder {
			case "host":
				value, err = daemonproto.DecodeProcessHostIdentity(raw)
			case "launch":
				value, err = daemonproto.DecodeProcessLaunchRecord(raw)
			case "record_request":
				value, err = daemonproto.DecodeWorkerProcessRecordParams(raw)
			case "record_result":
				value, err = daemonproto.DecodeWorkerProcessRecordResult(raw)
			case "recovery":
				value, err = daemonproto.DecodeProcessRecoveryRecord(raw)
			case "apply_request":
				value, err = daemonproto.DecodeWorkerProcessRecoveryApplyParams(raw)
			case "apply_result":
				value, err = daemonproto.DecodeWorkerProcessRecoveryApplyResult(raw)
			default:
				t.Fatal("unknown process recovery vector decoder")
			}
			if (err == nil) != v.Valid {
				t.Fatalf("valid=%v: %v", v.Valid, err)
			}
			if v.Valid && err == nil {
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var before, after any
				if err := json.Unmarshal(raw, &before); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &after); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("decoded recovery payload changed")
				}
			}
			if !v.Valid && (v.ErrorContains == "" || err == nil || !strings.Contains(err.Error(), v.ErrorContains)) {
				t.Fatalf("wrong refusal: got %v want %q", err, v.ErrorContains)
			}
			if err != nil && strings.Contains(err.Error(), "private-canary") {
				t.Fatal("decoder exposed a payload value")
			}
		})
	}
}
