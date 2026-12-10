package conformancetest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"sync"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// AdhocLauncher owns test-launch authentication, independently of the provider.
type AdhocLauncher struct {
	mu        sync.Mutex
	Bootstrap daemonproto.AdhocLaunchBootstrap
	key       ed25519.PrivateKey
	sequence  uint64
}

func NewAdhocLauncher(t *testing.T, audience string) *AdhocLauncher {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return &AdhocLauncher{Bootstrap: daemonproto.AdhocLaunchBootstrap{Version: 2, HostIncarnation: base64.RawURLEncoding.EncodeToString(nonce[:]), Audience: audience, KeyID: "conformance-launch", PublicKey: pub}, key: key}
}
func (l *AdhocLauncher) Attachment(t *testing.T, c daemonproto.AdhocContractResult, issuer daemonproto.AdhocIssuerBootstrap) daemonproto.AdhocIssuerAttachment {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sequence == math.MaxUint64 {
		t.Fatal("launch sequence exhausted")
	}
	l.sequence++
	p, err := daemonproto.SignAdhocIssuerAttachment(daemonproto.AdhocIssuerAttachmentClaims{Version: 1, HostIncarnation: l.Bootstrap.HostIncarnation, LaunchKeyID: l.Bootstrap.KeyID, ProviderIncarnation: c.ProviderIncarnation, Sequence: strconv.FormatUint(l.sequence, 10), AdhocAttachmentScope: c.AdhocAttachmentScope, IssuerContext: issuer}, l.key)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func (l *AdhocLauncher) Attach(t *testing.T, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error), issuer daemonproto.AdhocIssuerBootstrap) {
	t.Helper()
	raw, err := invoke(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	for id, key := range issuer.Keys {
		one := issuer
		one.Keys = map[string]daemonproto.AdhocVerificationKey{id: key}
		p := l.Attachment(t, c, one)
		raw, err = json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		response, err := invoke(t.Context(), daemonproto.MethodTaskAdhocAttach, raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = daemonproto.DecodeAdhocIssuerAttachmentResult(response, p); err != nil {
			t.Fatal(err)
		}
	}
}

type AdhocAttachmentFactory func(*testing.T, daemonproto.AdhocLaunchBootstrap, *AdhocIssuer) AdhocFixture

// RunAdhocIssuerAttachments exercises the deferred authentication boundary using
// only public types and the provider's actual method port/native durable ledger.
func RunAdhocIssuerAttachments(t *testing.T, audience string, factory AdhocAttachmentFactory) {
	t.Helper()
	for _, name := range []string{"missing-context", "forged-attachment", "control-replay", "restart-and-lost-reply", "host-restart"} {
		t.Run(name, func(t *testing.T) {
			issuer := NewAdhocIssuer(t)
			launcher := NewAdhocLauncher(t, audience)
			f := factory(t, launcher.Bootstrap, issuer)
			if f.Invoke == nil || f.Relaunch == nil || f.Restart == nil || f.Observe == nil || f.HostResourcesAbsent == nil {
				t.Fatal("incomplete attachment fixture")
			}
			if !f.HostResourcesAbsent() {
				t.Fatal("attachment provider requires host storage")
			}
			raw, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
			if err != nil {
				t.Fatal(err)
			}
			c, err := daemonproto.DecodeAdhocContractResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			context := daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: audience, Keys: issuer.Keys(audience)}
			attachment := launcher.Attachment(t, c, context)
			reserve := issuer.Sign(t, issuer.Operation(f.Scope, "reserve", "reserve"))
			adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_bootstrap_required")
			send := func(p daemonproto.AdhocIssuerAttachment) (daemonproto.AdhocIssuerAttachmentResult, error) {
				raw, err := json.Marshal(p)
				if err != nil {
					return daemonproto.AdhocIssuerAttachmentResult{}, err
				}
				response, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocAttach, raw)
				if err != nil {
					return daemonproto.AdhocIssuerAttachmentResult{}, err
				}
				return daemonproto.DecodeAdhocIssuerAttachmentResult(response, p)
			}
			if name == "forged-attachment" {
				bad := attachment
				bad.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
				before := f.Observe()
				_, err = send(bad)
				var refusal *transport.ProtocolError
				if !errors.As(err, &refusal) || refusal.ErrorKind() != "adhoc_reference_issuer_untrusted" {
					t.Fatalf("forged attachment: %v", err)
				}
				if f.Observe() != before {
					t.Fatal("forged attachment mutated provider")
				}
			}
			first, err := send(attachment)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := send(attachment)
			if err != nil || replay != first {
				t.Fatalf("attachment replay changed ack: %v %v", replay, err)
			}
			if name == "control-replay" {
				newer := launcher.Attachment(t, c, context)
				if _, err = send(newer); err != nil {
					t.Fatal(err)
				}
				if _, err = send(attachment); err == nil {
					t.Fatal("stale control reinstalled trust")
				}
			}
			receipt := adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
			duplicate := adhocCall(t, f, daemonproto.MethodTaskAdhocInspect, reserve)
			left, e1 := json.Marshal(duplicate.Receipt)
			right, e2 := json.Marshal(receipt.Receipt)
			if e1 != nil || e2 != nil || string(left) != string(right) || !duplicate.Historical {
				t.Fatal("inspect lost original receipt")
			}
			if name == "restart-and-lost-reply" {
				f.Restart()
				if _, err = send(attachment); err == nil {
					t.Fatal("old control survived provider restart")
				}
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocInspect, reserve, "adhoc_reference_bootstrap_required")
				launcher.Attach(t, f.Invoke, context)
				again := adhocCall(t, f, daemonproto.MethodTaskAdhocInspect, reserve)
				if !again.Historical {
					t.Fatal("restart re-admitted historical effect")
				}
			}

			if name == "host-restart" {
				nextHost := NewAdhocLauncher(t, audience)
				f.Relaunch(nextHost.Bootstrap)
				if _, err = send(attachment); err == nil {
					t.Fatal("old host launch root survived relaunch")
				}
				nextHost.Attach(t, f.Invoke, context)
				historical := adhocCall(t, f, daemonproto.MethodTaskAdhocInspect, reserve)
				actual, e := json.Marshal(historical.Receipt)
				if e != nil || !historical.Historical || string(actual) != string(right) {
					t.Fatal("new host lost immutable historical receipt")
				}
			}
			if observation := f.Observe(); observation.Slots != 1 || observation.Effects != 1 {
				t.Fatalf("attachment/replay duplicated effect: %+v", observation)
			}
		})
	}
}
