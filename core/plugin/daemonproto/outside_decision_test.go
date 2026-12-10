package daemonproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func decisionFixture(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("conformancetest/testdata/outside_decision/worker.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOutsideDecisionAuthority(t *testing.T) {
	raw := decisionFixture(t)
	a, err := DecodeOutsideDecisionAuthority(raw)
	if err != nil {
		t.Fatal(err)
	}
	if a.Worker.Source.Admission.ProviderAdmissionKey != "opaque-provider-key-fixture" {
		t.Fatal("admission key lost")
	}
	digest, err := OutsideDecisionLeaseDigest("ns-fixture", a.Worker.Lease)
	if err != nil || digest != "f0630284915aa3815ae5e27808b61008487d082cdf0f30804425534362960f05" {
		t.Fatalf("lease vector: %s %v", digest, err)
	}
	for name, bad := range map[string]string{
		"duplicate":           strings.Replace(string(raw), `"kind": "worker"`, `"kind": "worker", "kind": "worker"`, 1),
		"unknown":             strings.Replace(string(raw), `"kind": "worker"`, `"kind": "worker", "extra": true`, 1),
		"null arm":            strings.Replace(string(raw), `"worker": {`, `"adhoc": null, "worker": {`, 1),
		"unknown kind":        strings.Replace(string(raw), `"kind": "worker"`, `"kind": "other"`, 1),
		"missing admission":   strings.Replace(string(raw), `"provider_admission_key"`, `"producer_key"`, 1),
		"run mismatch":        strings.Replace(string(raw), `"run_id": "run-fixture"`, `"run_id": "other-run"`, 1),
		"attempt mismatch":    strings.Replace(string(raw), `"attempt": 1`, `"attempt": 2`, 1),
		"generation mismatch": strings.Replace(string(raw), `"lease_generation": "1"`, `"lease_generation": "2"`, 1),
		"token mismatch":      strings.Replace(string(raw), `"lease_token": "test-owned-token"`, `"lease_token": "different-secret"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeOutsideDecisionAuthority([]byte(bad)); err == nil {
				t.Fatal("accepted malformed authority")
			} else if strings.Contains(err.Error(), "secret") {
				t.Fatal("credential leak")
			}
		})
	}
}

func TestOutsideDecisionWirePins(t *testing.T) {
	want := []string{"outside_decision_contract", "outside_decision_context", "outside_decision_inventory", "outside_decision_publish", "outside_decision_publication_read", "outside_decision_selection_authorize", "outside_decision_selection_read"}
	got := OutsideDecisionMethods()
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got)
		}
	}
	if OutsideDecisionContract != "outside-decision-context-v1" || OutsideDecisionCoherence != "coherent-entity-decision-v1" || OutsideDecisionReservation != "context-fenced-reservation-v1" || OutsideDecisionPublication != "publication-receipts-v1" || OutsideDecisionOutcomeAuthorization != "owner-serialized-outcome-v1" || OutsideDecisionContextRevision != "outside_decision_context_revision" {
		t.Fatal("wire marker changed")
	}
	assertKeys(t, OutsideDecisionAdmissionIdentity{}, []string{"provider_namespace", "repo_root", "provider_admission_key", "run_id"})
	assertKeys(t, OutsideDecisionSelectionReceipt{}, []string{"version", "receipt_id", "authority_namespace", "source", "outcome_id", "event_id", "sequence", "event_digest", "publication_digest", "authorized_at"})
	assertKeys(t, OutsideDecisionPublicationReceipt{}, []string{"version", "receipt_id", "provider_namespace", "outcome_id", "selected_event_id", "entity_ref", "decision_id", "decision_revision", "request_digest", "acknowledged_at", "source_binding_digest"})
}

func TestOutsideDecisionReservation(t *testing.T) {
	p := WorkSessionReserveParams{Begin: DispatchSessionBegin{ExecutionSource: "redispatch", Metadata: map[string]string{}}}
	if ValidateOutsideDecisionReservation(p) == nil {
		t.Fatal("missing context token accepted")
	}
	p.Begin.Metadata[OutsideDecisionContextRevision] = "context-fixture"
	if err := ValidateOutsideDecisionReservation(p); err != nil {
		t.Fatal(err)
	}
}

func TestOutsideDecisionMethods(t *testing.T) {
	for _, method := range OutsideDecisionMethods() {
		t.Run(method, func(t *testing.T) {
			name := strings.TrimPrefix(method, "outside_decision_")
			q, err := os.ReadFile("conformancetest/testdata/outside_decision/" + name + "_request.json")
			if err != nil {
				t.Fatal(err)
			}
			r, err := os.ReadFile("conformancetest/testdata/outside_decision/" + name + "_response.json")
			if err != nil {
				t.Fatal(err)
			}
			request, err := DecodeOutsideDecisionRequest(method, q)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = DecodeOutsideDecisionResponse(request, r); err != nil {
				t.Fatal(err)
			}
			for _, input := range []struct {
				label   string
				raw     []byte
				request bool
			}{{"request", q, true}, {"response", r, false}} {
				var fields map[string]json.RawMessage
				if err = json.Unmarshal(input.raw, &fields); err != nil {
					t.Fatal(err)
				}
				for key := range fields {
					saved := fields[key]
					delete(fields, key)
					bad, e := json.Marshal(fields)
					if e != nil {
						t.Fatal(e)
					}
					var err error
					if input.request {
						_, err = DecodeOutsideDecisionRequest(method, bad)
					} else {
						_, err = DecodeOutsideDecisionResponse(request, bad)
					}
					if err == nil {
						t.Fatalf("%s missing %s accepted", input.label, key)
					}
					fields[key] = json.RawMessage(`null`)
					bad, e = json.Marshal(fields)
					if e != nil {
						t.Fatal(e)
					}
					if input.request {
						_, err = DecodeOutsideDecisionRequest(method, bad)
					} else {
						_, err = DecodeOutsideDecisionResponse(request, bad)
					}
					if err == nil {
						t.Fatalf("%s null %s accepted", input.label, key)
					}
					fields[key] = saved
				}
				fields["unknown"] = json.RawMessage(`true`)
				bad, e := json.Marshal(fields)
				if e != nil {
					t.Fatal(e)
				}
				if input.request {
					_, err = DecodeOutsideDecisionRequest(method, bad)
				} else {
					_, err = DecodeOutsideDecisionResponse(request, bad)
				}
				if err == nil {
					t.Fatalf("%s unknown field accepted", input.label)
				}
			}
			if method != MethodOutsideDecisionContract {
				bad := strings.Replace(string(r), `"provider_namespace": "ns-fixture"`, `"provider_namespace": "other-owner"`, 1)
				if _, err = DecodeOutsideDecisionResponse(request, []byte(bad)); err == nil {
					t.Fatal("namespace mismatch accepted")
				}
			}
		})
	}
	if _, err := DecodeOutsideDecisionRequest("unknown", []byte(`{}`)); err == nil {
		t.Fatal("unknown method accepted")
	}
}

func TestOutsideDecisionDigestVectors(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile("conformancetest/testdata/outside_decision/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var want map[string]string
	if err := json.Unmarshal(read("digest_vectors"), &want); err != nil {
		t.Fatal(err)
	}
	q, err := DecodeOutsideDecisionPublishParams(read("publish_request"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := OutsideDecisionAuthoritySource(q.Authority)
	if err != nil {
		t.Fatal(err)
	}
	sourceDigest, err := OutsideDecisionSourceDigest(source)
	if err != nil {
		t.Fatal(err)
	}
	if sourceDigest != want["source"] || q.RequestDigest != want["publication"] {
		t.Fatal("source/publication preimage changed")
	}
	selected, err := DecodeOutsideDecisionSelectionAuthorizeParams(read("selection_authorize_request"))
	if err != nil {
		t.Fatal(err)
	}
	if selected.EventDigest != want["event"] {
		t.Fatal("complete event preimage changed")
	}
	r, err := DecodeOutsideDecisionPublishResult(read("publish_response"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := DispatchRequestDigest(raw)
	if err != nil || digest != want["publication_receipt"] {
		t.Fatal("receipt preimage changed", err)
	}
}

func TestOutsideDecisionAdhoc(t *testing.T) {
	raw, err := os.ReadFile("conformancetest/testdata/outside_decision/adhoc.json")
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Authority         OutsideDecisionAuthority `json:"authority"`
		PublicKey         string                   `json:"public_key_hex"`
		OperationDigest   string                   `json:"operation_digest"`
		PublicationDigest string                   `json:"publication_digest"`
	}
	if err = json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(vector.Authority)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := DecodeOutsideDecisionAuthority(b)
	if err != nil {
		t.Fatal(err)
	}
	effect := authority.Adhoc.Effect
	pub, err := hex.DecodeString(vector.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	trust := AdhocEffectTrust{Scope: effect.Operation.Scope, Keys: map[string]AdhocVerificationKey{"key-fixture": {IssuerID: "issuer-fixture", IssuerEpoch: "epoch-fixture", Audience: "provider-fixture", PublicKey: ed25519.PublicKey(pub)}}}
	if _, err = AuthenticateAdhocEffectReference(effect, trust); err != nil {
		t.Fatal(err)
	}
	digest, err := AdhocOperationDigest(effect.Operation)
	if err != nil || digest != vector.OperationDigest {
		t.Fatal("signed operation digest changed", err)
	}
	command, err := DecodeTaskAdhocCommand(effect.Operation.Command)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(command.Event)
	if err != nil {
		t.Fatal(err)
	}
	request := OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: "ns-fixture", Authority: authority, OutcomeID: "outcome-fixture", SelectedEventID: "selected-fixture", RequestDigest: vector.PublicationDigest, Payload: payload}
	b, err = json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeOutsideDecisionPublishParams(b); err != nil {
		t.Fatal(err)
	}
	request.OutcomeID = "changed-outcome"
	b, err = json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeOutsideDecisionPublishParams(b); err == nil {
		t.Fatal("signed event correlation changed")
	}
	effect.Reference.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	if _, err = AuthenticateAdhocEffectReference(effect, trust); err == nil {
		t.Fatal("forged signature authenticated")
	}
	selected := OutsideDecisionSelectionAuthorizeParams{Version: 1, ExpectedProviderNamespace: "ns-fixture", Authority: authority}
	b, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeOutsideDecisionSelectionAuthorizeParams(b); err == nil {
		t.Fatal("provider authorized host-native selection")
	}
}

func TestOutsideDecisionRedaction(t *testing.T) {
	a, err := DecodeOutsideDecisionAuthority(decisionFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{a, *a.Worker, OutsideDecisionPublishParams{Authority: a}, OutsideDecisionSelectionAuthorizeParams{Authority: a}} {
		for _, format := range []string{"%v", "%+v", "%#v"} {
			if strings.Contains(fmt.Sprintf(format, v), a.Worker.LeaseToken) {
				t.Fatal("private authority leaked through formatting")
			}
		}
	}
}
