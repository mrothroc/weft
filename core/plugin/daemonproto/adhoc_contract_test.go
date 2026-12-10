package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAdhocReferenceMandatoryContract(t *testing.T) {
	scope := AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: "/source"}
	c := AdhocContractResult{Version: 2, ProviderIncarnation: strings.Repeat("A", 43), Supported: true, ReferenceVersion: 1, OperationVersion: 2, AdhocAttachmentScope: scope, Admission: "host-issued-reference-v1", Retention: "authority-lifetime", Methods: AdhocEffectMethods()}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocContractResult(raw); err != nil {
		t.Fatal(err)
	}
	c.Version = 1
	raw, err = json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocContractResult(raw); err == nil {
		t.Fatal("v1-only provider accepted")
	}
	c.Version = 2
	c.Methods = c.Methods[:len(c.Methods)-1]
	raw, err = json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocContractResult(raw); err == nil {
		t.Fatal("missing cancellation method accepted")
	}
	if _, err = DecodeAdhocContractParams([]byte(`{}`)); err == nil {
		t.Fatal("missing version accepted")
	}
}

func TestAdhocReferenceBootstrapClosed(t *testing.T) {
	p, trust, _, _ := referenceFixture(t)
	raw, err := json.Marshal(AdhocIssuerBootstrap{Version: 1, Audience: p.Operation.Scope.Audience, Keys: trust.Keys})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocIssuerBootstrap(raw); err != nil {
		t.Fatal(err)
	}
	missing := strings.Replace(string(raw), `,"history_only":false`, "", 1)
	if _, err = DecodeAdhocIssuerBootstrap([]byte(missing)); err == nil {
		t.Fatal("nested required key status missing from trusted bootstrap")
	}
}
