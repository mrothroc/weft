package daemonproto_test

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestDispatchSettlementDigestVectors(t *testing.T) {
	conformancetest.RunCanonicalJSON(t)
	raw, err := os.ReadFile("settlementtest/testdata/digest_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Positive []struct {
			ID        string `json:"id"`
			Helper    string `json:"helper"`
			Input     string `json:"input_utf8_hex"`
			Canonical string `json:"canonical_utf8_hex"`
			Digest    string `json:"expected_digest"`
		} `json:"positive_vectors"`
	}
	if err = json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Positive) != 36 {
		t.Fatal("missing corpus")
	}
	for _, v := range corpus.Positive {
		t.Run(v.ID, func(t *testing.T) {
			input, e := hex.DecodeString(v.Input)
			if e != nil {
				t.Fatal(e)
			}
			var envelope struct {
				Binding       daemonproto.DispatchLifecycleBinding `json:"binding"`
				Command       json.RawMessage                      `json:"command"`
				RequestDigest string                               `json:"request_digest"`
			}
			if e = json.Unmarshal(input, &envelope); e != nil {
				t.Fatal(e)
			}
			var got string
			switch {
			case strings.HasPrefix(v.Helper, "DispatchSettlementCommandDigest"):
				command, de := daemonproto.DecodeDispatchSettlementCommand(envelope.Command)
				if de != nil {
					t.Fatal(de)
				}
				got, e = daemonproto.DispatchSettlementCommandDigest(envelope.Binding, command)
			case v.Helper == "DispatchLifecycleCommandDigest":
				var command daemonproto.DispatchLifecycleCommand
				if e = json.Unmarshal(envelope.Command, &command); e != nil {
					t.Fatal(e)
				}
				got, e = daemonproto.DispatchLifecycleCommandDigest(envelope.Binding, command)
			case v.Helper == "DispatchAcceptanceDigest":
				got, e = daemonproto.DispatchAcceptanceDigest(envelope.Binding, envelope.RequestDigest)
			default:
				got, e = daemonproto.DispatchRequestDigest(input)
			}
			if e != nil || got != v.Digest {
				t.Fatalf("digest=%s error=%v want=%s", got, e, v.Digest)
			}
			t.Logf("GO_DIGEST %s %s", v.ID, got)
			canonical, e := hex.DecodeString(v.Canonical)
			if e != nil {
				t.Fatal(e)
			}
			if want, e := daemonproto.DispatchRequestDigest(canonical); e != nil || want != got {
				t.Fatal("canonical preimage differs", e)
			}
		})
	}
}

func TestDispatchSettlementCommandClosedAndRequired(t *testing.T) {
	valid := `{"kind":"resolve","escalation_revision":"r1","answer":"answer","actor":"actor","acceptance_effect_id":"accepted","acceptance_command_digest":"` + strings.Repeat("a", 64) + `"}`
	if _, err := daemonproto.DecodeDispatchSettlementCommand(json.RawMessage(valid)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(valid, `"answer":"answer"`, `"answer":null`, 1),
		strings.Replace(valid, `"answer":"answer",`, ``, 1),
		strings.Replace(valid, `"answer":"answer"`, `"answer":""`, 1),
		strings.Replace(valid, `"answer":"answer"`, `"answer":"`+strings.Repeat("é", 2048)+`a"`, 1),
		strings.Replace(valid, `"kind":"resolve"`, `"kind":"resolve","Kind":"resolve"`, 1),
		strings.TrimSuffix(valid, "}") + `,"unknown":true}`,
	} {
		if _, err := daemonproto.DecodeDispatchSettlementCommand(json.RawMessage(bad)); err == nil {
			t.Fatal("invalid command accepted")
		}
	}
}

func TestDispatchSettlementRejectedVectors(t *testing.T) {
	raw, err := os.ReadFile("settlementtest/testdata/digest_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Rejected []struct {
			ID     string `json:"id"`
			Helper string `json:"helper"`
			Input  string `json:"input_utf8_hex"`
		} `json:"rejection_vectors"`
	}
	if err = json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Rejected) != 14 {
		t.Fatal("missing rejection corpus")
	}
	for _, v := range corpus.Rejected {
		t.Run(v.ID, func(t *testing.T) {
			input, err := hex.DecodeString(v.Input)
			if err != nil {
				t.Fatal(err)
			}
			var digest string
			if v.Helper == "DispatchRequestDigest" {
				digest, err = daemonproto.DispatchRequestDigest(input)
			} else {
				var envelope struct {
					Binding daemonproto.DispatchLifecycleBinding `json:"binding"`
					Command json.RawMessage                      `json:"command"`
				}
				if err = json.Unmarshal(input, &envelope); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(v.Helper, "DispatchSettlementCommandDigest") {
					var c daemonproto.DispatchSettlementCommand
					c, err = daemonproto.DecodeDispatchSettlementCommand(envelope.Command)
					if err == nil {
						digest, err = daemonproto.DispatchSettlementCommandDigest(envelope.Binding, c)
					}
				} else {
					var c daemonproto.DispatchLifecycleCommand
					if err = json.Unmarshal(envelope.Command, &c); err == nil {
						digest, err = daemonproto.DispatchLifecycleCommandDigest(envelope.Binding, c)
					}
				}
			}
			if err == nil || digest != "" {
				t.Fatal("invalid typed input produced a digest")
			}
		})
	}
}

func TestDispatchSettlementReceiptCannotReuseAcceptanceIdentity(t *testing.T) {
	raw, err := os.ReadFile("settlementtest/testdata/digest_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Fixtures struct {
			Binding daemonproto.DispatchLifecycleBinding  `json:"binding"`
			Command daemonproto.DispatchSettlementCommand `json:"settlement_command"`
		} `json:"fixtures"`
	}
	if err = json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	b, c := corpus.Fixtures.Binding, corpus.Fixtures.Command
	digest, err := daemonproto.DispatchSettlementCommandDigest(b, c)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	r := daemonproto.DispatchSettlementReceipt{Version: 1, Binding: b, EffectID: "resolve-effect", Kind: "resolve", CommandDigest: digest, AppliedGeneration: "1", Result: "applied", AcknowledgedAt: now, Command: c, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: b.EscalationID, TaskID: b.TaskID, PreviousRevision: c.EscalationRevision, Revision: "resolved-r2", Answer: c.Answer, ResolvedBy: c.Actor, ResolvedAt: now}}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchSettlementReceipt(body); err != nil {
		t.Fatal(err)
	}
	r.EffectID = c.AcceptanceEffectID
	body, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchSettlementReceipt(body); err == nil {
		t.Fatal("resolution reused acceptance identity")
	}
}
