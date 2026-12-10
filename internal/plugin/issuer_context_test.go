package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type issuerContextFixture struct {
	value daemonproto.AdhocIssuerBootstrap
}

func (f issuerContextFixture) ReferenceBootstrapForKey(context.Context, string, string) (daemonproto.AdhocIssuerBootstrap, error) {
	return f.value, nil
}

func TestIssuerContextClosedBuilder(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	scope := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
	contract := daemonproto.NewAdhocContractResult(scope, strings.Repeat("A", 43))
	source := issuerContextFixture{daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "provider", Keys: map[string]daemonproto.AdhocVerificationKey{"key": {IssuerID: "issuer", IssuerEpoch: "epoch", Audience: "provider", PublicKey: public}}}}
	snapshot, err := BuildAdhocIssuerContext(t.Context(), source, "provider", root, contract, "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SourceRoot != root || snapshot.IssuerContext.Keys["key"].IssuerEpoch != "epoch" {
		t.Fatal("wrong context")
	}
	secretSource := source
	secretSource.value.Keys = map[string]daemonproto.AdhocVerificationKey{"key": {IssuerID: "issuer", IssuerEpoch: "epoch", Audience: "provider", PublicKey: []byte(private)}}
	if _, err := BuildAdhocIssuerContext(t.Context(), secretSource, "provider", root, contract, ""); err == nil {
		t.Fatal("builder accepted private material as a public key")
	}
	original := snapshot.IssuerContext.Keys["key"].PublicKey[0]
	public[0] ^= 1
	delete(source.value.Keys, "key")
	if snapshot.IssuerContext.Keys["key"].PublicKey[0] != original {
		t.Fatal("returned issuer snapshot aliases source key bytes")
	}
	if len(snapshot.IssuerContext.Keys) != 1 {
		t.Fatal("returned issuer snapshot aliases source key map")
	}
	source.value.Keys = snapshot.IssuerContext.Keys
	wrongAudience := contract
	wrongAudience.Audience = "other-provider"
	if _, err := BuildAdhocIssuerContext(t.Context(), source, "provider", root, wrongAudience, ""); err == nil {
		t.Fatal("wrong audience accepted")
	}
	scope.SourceRoot = t.TempDir()
	contract.AdhocAttachmentScope = scope
	if _, err := BuildAdhocIssuerContext(t.Context(), source, "provider", root, contract, ""); err == nil {
		t.Fatal("wrong root accepted")
	}
}

func TestIssuerContextLoadSubsetMetadataDependency(t *testing.T) {
	selected := reconcileTestPlugin("provider", SourceProject, map[string]*Component{"daemon": {Enabled: true}}).Discovered
	selected.Manifest.Version = "1.0.0"
	selected.Manifest.Transport = "stdio"
	var err error
	selected.Manifest.Binary, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selected.Manifest.Dependencies = []Dependency{{Name: "metadata", Version: "1.0.0"}}
	dependency := reconcileTestPlugin("metadata", SourceProject, map[string]*Component{"storage": {Enabled: true}}).Discovered
	dependency.Manifest.Transport = "stdio"
	dependency.Manifest.Binary = "/not-present-must-never-resolve"
	dependency.Manifest.Credentials = []Credential{{Name: "unrelated", EnvVar: "GO_WEFT_ABSENT_DEPENDENCY_SECRET", Required: true}}
	pm := NewPluginManager()
	if err := pm.LoadSubset([]DiscoveredPlugin{selected}, []DiscoveredPlugin{selected, dependency}); err != nil {
		t.Fatal(err)
	}
	if _, ok := pm.GetPlugin("metadata"); ok {
		t.Fatal("metadata dependency constructed a transport")
	}
	if err := NewPluginManager().LoadSubset([]DiscoveredPlugin{selected}, []DiscoveredPlugin{selected}); err == nil {
		t.Fatal("missing dependency accepted")
	}
}
