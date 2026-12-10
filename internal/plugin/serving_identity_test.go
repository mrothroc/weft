package plugin

import "testing"

func TestServingIdentityFromDiscovered(t *testing.T) {
	for _, source := range []string{SourceProject, SourceUser, SourceInstalled, SourceEmbedded, SourceBundled} {
		t.Run(source, func(t *testing.T) {
			dp := DiscoveredPlugin{Source: source, Manifest: &Manifest{Name: "example", Version: "2.3"}}
			got := ServingIdentityFromDiscovered(dp)
			if got != (ServingPluginIdentity{ID: "example", Origin: source, Version: "2.3"}) {
				t.Fatalf("identity=%+v", got)
			}
			dp.Manifest.Version = "new"
			if got.Version != "2.3" {
				t.Fatal("identity changed with manifest")
			}
		})
	}
	if got := ServingIdentityFromDiscovered(DiscoveredPlugin{}); got != (ServingPluginIdentity{}) {
		t.Fatal(got)
	}
}
