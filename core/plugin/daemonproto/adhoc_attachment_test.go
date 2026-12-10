package daemonproto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func attachmentFixture(t *testing.T) (AdhocLaunchBootstrap, AdhocIssuerAttachment, ed25519.PrivateKey) {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	random := func() string {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	launch := AdhocLaunchBootstrap{Version: 2, HostIncarnation: random(), Audience: "provider", KeyID: "launch-key", PublicKey: pub}
	scope := AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: "/source"}
	c := AdhocIssuerAttachmentClaims{Version: 1, HostIncarnation: launch.HostIncarnation, LaunchKeyID: launch.KeyID, ProviderIncarnation: random(), Sequence: "1", AdhocAttachmentScope: scope, IssuerContext: AdhocIssuerBootstrap{Version: 1, Audience: "provider", Keys: map[string]AdhocVerificationKey{"effect-key": {IssuerID: "issuer", IssuerEpoch: "epoch", Audience: "provider", PublicKey: pub}}}}
	p, err := SignAdhocIssuerAttachment(c, private)
	if err != nil {
		t.Fatal(err)
	}
	return launch, p, private
}
func TestAdhocReferenceIssuerAttachmentAuthentication(t *testing.T) {
	launch, p, key := attachmentFixture(t)
	for _, kind := range []string{"valid", "signature", "host", "provider", "scope", "scope-audience", "scope-namespace", "scope-partition", "scope-root", "launch-key", "launch-audience", "self-key", "inner-audience", "many-keys", "domain"} {
		t.Run(kind, func(t *testing.T) {
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			request, err := DecodeAdhocIssuerAttachment(raw)
			if err != nil {
				t.Fatal(err)
			}
			root := launch
			scope := p.Claims.AdhocAttachmentScope
			incarnation := p.Claims.ProviderIncarnation
			switch kind {
			case "signature":
				request.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
			case "host":
				root.HostIncarnation = "B" + strings.Repeat("A", 42)
			case "provider":
				incarnation = "other"
			case "scope":
				scope.StoreID = "other"
			case "scope-audience":
				scope.Audience = "other"
			case "scope-namespace":
				scope.ProviderNamespace = "other"
			case "scope-partition":
				scope.ProviderPartition = "other"
			case "scope-root":
				scope.SourceRoot = "/other"
			case "launch-key":
				root.KeyID = "other"
			case "launch-audience":
				root.Audience = "other"
			case "self-key":
				pub, _, e := ed25519.GenerateKey(rand.Reader)
				if e != nil {
					t.Fatal(e)
				}
				root.PublicKey = pub
			case "inner-audience":
				request.Claims.IssuerContext.Audience = "other"
				innerKey := request.Claims.IssuerContext.Keys["effect-key"]
				innerKey.Audience = "other"
				request.Claims.IssuerContext.Keys["effect-key"] = innerKey
				request, err = SignAdhocIssuerAttachment(request.Claims, key)
			case "many-keys":
				request.Claims.IssuerContext.Keys["extra"] = request.Claims.IssuerContext.Keys["effect-key"]
				request, err = SignAdhocIssuerAttachment(request.Claims, key)
			case "domain":
				digest, e := adhocDigest(request.Claims)
				if e != nil {
					t.Fatal(e)
				}
				request.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(AdhocReferenceDomain+"\x00"+digest)))
			}
			if err == nil {
				_, err = AuthenticateAdhocIssuerAttachment(request, root, incarnation, scope)
			}
			if (err == nil) != (kind == "valid") {
				t.Fatalf("%s: %v", kind, err)
			}
		})
	}
}
func TestAdhocReferenceIssuerAttachmentReplay(t *testing.T) {
	launch, p, key := attachmentFixture(t)
	originalRaw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	original, err := DecodeAdhocIssuerAttachment(originalRaw)
	if err != nil {
		t.Fatal(err)
	}
	state := NewAdhocIssuerAttachments(launch, p.Claims.ProviderIncarnation, p.Claims.AdhocAttachmentScope)
	first, err := state.Attach(p)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := state.Attach(p)
	if err != nil || replay != first {
		t.Fatalf("exact replay %v %v", replay, err)
	}
	p.Claims.Sequence = "2"
	advancing, err := SignAdhocIssuerAttachment(p.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(advancing); err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(original); err == nil {
		t.Fatal("old attachment accepted before any key-role change")
	}
	conflicting := advancing
	conflicting.Claims.IssuerContext.ClockSkewNS++
	conflicting, err = SignAdhocIssuerAttachment(conflicting.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(conflicting); err == nil {
		t.Fatal("conflicting same-sequence attachment accepted")
	}
	p.Claims.Sequence = "3"
	k := p.Claims.IssuerContext.Keys["effect-key"]
	k.HistoryOnly = true
	p.Claims.IssuerContext.Keys["effect-key"] = k
	newer, err := SignAdhocIssuerAttachment(p.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(newer); err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(original); err == nil {
		t.Fatal("old attachment accepted")
	}
	newer.Claims.Sequence = "4"
	k.HistoryOnly = false
	newer.Claims.IssuerContext.Keys["effect-key"] = k
	promoted, err := SignAdhocIssuerAttachment(newer.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = state.Attach(promoted); err == nil {
		t.Fatal("historical key promoted")
	}
	if len(state.Bootstrap().Keys) != 1 {
		t.Fatal("trusted issuer key lost")
	}
}
func TestAdhocReferenceLaunchBootstrapClosed(t *testing.T) {
	launch, p, _ := attachmentFixture(t)
	raw, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocLaunchBootstrap(raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{append(raw, byte('x')), []byte(`{"version":2}`), []byte(strings.Replace(string(raw), `"version":2`, `"version":1`, 1)), []byte(`null`)} {
		if _, err = DecodeAdhocLaunchBootstrap(bad); err == nil {
			t.Fatalf("invalid launch accepted: %s", bad)
		}
	}
	request, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	ack := AdhocIssuerAttachmentResult{Version: 1, HostIncarnation: p.Claims.HostIncarnation, ProviderIncarnation: p.Claims.ProviderIncarnation, Sequence: "1", AttachmentDigest: "wrong"}
	response, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocIssuerAttachmentResult(response, p); err == nil {
		t.Fatal("substituted ack accepted")
	}
	if _, err = DecodeAdhocIssuerAttachment(append(request, []byte(`{}`)...)); err == nil {
		t.Fatal("trailing attachment accepted")
	}
}

func TestAdhocReferenceIssuerAttachmentClosed(t *testing.T) {
	_, p, _ := attachmentFixture(t)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"null": []byte(`null`), "trailing": append(append([]byte(nil), raw...), []byte(`{}`)...),
		"unknown":   []byte(strings.Replace(string(raw), `"claims":`, `"extra":0,"claims":`, 1)),
		"duplicate": []byte(strings.Replace(string(raw), `"version":1`, `"version":1,"version":1`, 1)),
		"alias":     []byte(strings.Replace(string(raw), `"host_incarnation":`, `"HostIncarnation":`, 1)),
		"oversize":  []byte(strings.Repeat(" ", adhocAttachmentLimit+1) + string(raw)),
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeAdhocIssuerAttachment(bad); err == nil {
				t.Fatal("invalid attachment accepted")
			}
		})
	}
}

func TestAdhocReferenceIssuerAttachmentCannotSubstituteKey(t *testing.T) {
	for _, field := range []string{"public-key", "issuer", "epoch", "audience"} {
		t.Run(field, func(t *testing.T) {
			launch, p, key := attachmentFixture(t)
			state := NewAdhocIssuerAttachments(launch, p.Claims.ProviderIncarnation, p.Claims.AdhocAttachmentScope)
			if _, err := state.Attach(p); err != nil {
				t.Fatal(err)
			}
			p.Claims.Sequence = "2"
			k := p.Claims.IssuerContext.Keys["effect-key"]
			switch field {
			case "public-key":
				pub, _, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				k.PublicKey = pub
			case "issuer":
				k.IssuerID = "other"
			case "epoch":
				k.IssuerEpoch = "B" + strings.Repeat("A", 42)
			case "audience":
				k.Audience = "other"
			}
			p.Claims.IssuerContext.Keys["effect-key"] = k
			changed, err := SignAdhocIssuerAttachment(p.Claims, key)
			if err == nil {
				_, err = state.Attach(changed)
			}
			if err == nil {
				t.Fatal("existing key identity substituted")
			}
		})
	}
}
