package daemonproto

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func recoveryWireDecoder(kind string) func(json.RawMessage) error {
	switch kind {
	case "host":
		return recoveryDecodeError(DecodeProcessHostIdentity)
	case "launch":
		return recoveryDecodeError(DecodeProcessLaunchRecord)
	case "record_request":
		return recoveryDecodeError(DecodeWorkerProcessRecordParams)
	case "record_result":
		return recoveryDecodeError(DecodeWorkerProcessRecordResult)
	case "recovery":
		return recoveryDecodeError(DecodeProcessRecoveryRecord)
	case "apply_request":
		return recoveryDecodeError(DecodeWorkerProcessRecoveryApplyParams)
	case "apply_result":
		return recoveryDecodeError(DecodeWorkerProcessRecoveryApplyResult)
	default:
		return nil
	}
}

func recoveryDecodeError[T any](decode func(json.RawMessage) (T, error)) func(json.RawMessage) error {
	return func(raw json.RawMessage) error {
		value, err := decode(raw)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		var before, after any
		if err = json.Unmarshal(raw, &before); err != nil {
			return err
		}
		if err = json.Unmarshal(encoded, &after); err != nil {
			return err
		}
		if !reflect.DeepEqual(before, after) {
			return errors.New("decoded recovery payload changed")
		}
		return nil
	}
}

func TestProcessRecoveryWireVectors(t *testing.T) {
	raw, err := os.ReadFile("conformancetest/testdata/process_recovery_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name          string `json:"name"`
		Decoder       string `json:"decoder"`
		Valid         bool   `json:"valid"`
		Payload       string `json:"payload"`
		ErrorContains string `json:"error_contains"`
	}
	if err = json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing recovery wire vectors")
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			decode := recoveryWireDecoder(v.Decoder)
			if decode == nil {
				t.Fatal("unknown recovery vector decoder")
			}
			err := decode([]byte(v.Payload))
			if (err == nil) != v.Valid {
				t.Fatalf("valid=%v: %v", v.Valid, err)
			}
			if !v.Valid && (v.ErrorContains == "" || err == nil || !strings.Contains(err.Error(), v.ErrorContains)) {
				t.Fatalf("wrong refusal: got %v want %q", err, v.ErrorContains)
			}
			if err != nil && strings.Contains(err.Error(), "private-canary") {
				t.Fatal("decoder leaked a payload value")
			}
			if !v.Valid {
				return
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(v.Payload), &fields); err != nil {
				t.Fatal(err)
			}
			for key := range fields {
				for _, mode := range []string{"missing", "null"} {
					t.Run(mode+"/"+key, func(t *testing.T) {
						copy := make(map[string]json.RawMessage, len(fields))
						for k, value := range fields {
							copy[k] = value
						}
						if mode == "missing" {
							delete(copy, key)
						} else {
							copy[key] = json.RawMessage("null")
						}
						raw, err := json.Marshal(copy)
						if err != nil {
							t.Fatal(err)
						}
						if err = decode(raw); err == nil {
							t.Fatal("accepted absent or null required branch member")
						}
					})
				}
			}
			for name, suffix := range map[string]string{
				"unknown": `,"extra":"private-canary"}`,
			} {
				t.Run(name, func(t *testing.T) {
					bad := strings.TrimSuffix(v.Payload, "}") + suffix
					if err := decode([]byte(bad)); err == nil {
						t.Fatal("accepted unknown member")
					}
				})
			}
			t.Run("invalid_utf8", func(t *testing.T) {
				bad := append([]byte(`{"extra":"`), 0xff)
				bad = append(bad, []byte(`"}`)...)
				if err := decode(bad); err == nil {
					t.Fatal("accepted invalid UTF-8")
				}
			})
		})
	}
}

func TestProcessRecoveryBeginOperationID(t *testing.T) {
	got, err := ProcessRecoveryBeginOperationID("22222222-2222-4222-8222-222222222222")
	if err != nil || got != "644ce676-cda0-5dca-881e-234da7d3017d" {
		t.Fatalf("begin operation vector: %q/%v", got, err)
	}
	for _, bad := range []string{"", "bad", "22222222222242228222222222222222", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"} {
		if _, err := ProcessRecoveryBeginOperationID(bad); err == nil {
			t.Fatal("accepted noncanonical finish operation ID")
		}
	}
}

func TestProcessHostDerivationWire(t *testing.T) {
	legacy := `{"scope_id":"` + strings.Repeat("a", 64) + `","boot_id":"` + strings.Repeat("b", 64) + `"}`
	tagged := func(version string) string {
		return strings.TrimSuffix(legacy, "}") + `,"derivation_version":` + version + `}`
	}
	for _, raw := range []string{legacy, tagged("2")} {
		got, err := DecodeProcessHostIdentity([]byte(raw))
		if err != nil {
			t.Errorf("valid process host refused: %v", err)
			continue
		}
		if encoded := releaseJSON(t, got); string(encoded) != raw {
			t.Errorf("host encoding changed: got %s want %s", encoded, raw)
		}
	}
	for _, invalid := range []string{"0", "1", "3", "-2", "null", "2.0", `"2"`} {
		if _, err := DecodeProcessHostIdentity([]byte(tagged(invalid))); err == nil {
			t.Errorf("invalid derivation accepted: %s", invalid)
		}
	}
}

func TestProcessRecoveryDerivationBindsProof(t *testing.T) {
	status := recoveryStatusFixture(t)
	legacy := *status.Recovery
	if _, err := DecodeProcessRecoveryRecord(releaseJSON(t, legacy)); err != nil {
		t.Fatalf("historical recovery digest refused: %v", err)
	}
	hostJSON := strings.TrimSuffix(string(releaseJSON(t, legacy.Host)), "}") + `,"derivation_version":2}`
	versionedHost, err := DecodeProcessHostIdentity([]byte(hostJSON))
	if err != nil {
		t.Fatal(err)
	}

	observation := legacy
	observation.Host = versionedHost
	observation.Digest, err = recoveryRecordDigest(observation)
	if err != nil || observation.Digest == legacy.Digest {
		t.Fatalf("derivation was omitted from the record digest: %v", err)
	}
	if _, err := DecodeProcessRecoveryRecord(releaseJSON(t, observation)); err != nil {
		t.Fatalf("versioned recovery record refused: %v", err)
	}
	stripped := observation
	stripped.Host = legacy.Host
	if _, err := DecodeProcessRecoveryRecord(releaseJSON(t, stripped)); err == nil {
		t.Fatal("stripped recovery origin retained the authority of the original digest")
	}

	p := WorkerProcessRecoveryApplyParams{
		Version: ProcessDrainRecoveryVersion, Action: "finish_census", HoldID: status.HoldID,
		ExpectedHoldRevision: 2, OperationID: "22222222-2222-4222-8222-222222222222",
		CensusID: status.PendingCensusID, RecoveryDigest: observation.Digest,
		Host: versionedHost, Observation: &observation, Drain: status.Drain,
	}
	if _, err := DecodeWorkerProcessRecoveryApplyParams(releaseJSON(t, p)); err != nil {
		t.Fatalf("matching finish host refused: %v", err)
	}
	p.Host = legacy.Host
	if _, err := DecodeWorkerProcessRecoveryApplyParams(releaseJSON(t, p)); err == nil || !strings.Contains(err.Error(), "census host") {
		t.Fatalf("cross-derivation finish did not refuse its origin: %v", err)
	}
}
