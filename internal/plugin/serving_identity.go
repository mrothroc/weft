package plugin

// ServingPluginIdentity identifies the manifest selected with a transport.
// Version is a manifest declaration, not a binary attestation.
type ServingPluginIdentity struct {
	ID      string `json:"id"`
	Origin  string `json:"origin"`
	Version string `json:"version"`
}

// ServingIdentityFromDiscovered preserves the loader's exact source vocabulary.
func ServingIdentityFromDiscovered(dp DiscoveredPlugin) ServingPluginIdentity {
	if dp.Manifest == nil {
		return ServingPluginIdentity{}
	}
	return ServingPluginIdentity{ID: dp.Manifest.Name, Origin: dp.Source, Version: dp.Manifest.Version}
}
