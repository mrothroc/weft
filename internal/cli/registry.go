package cli

import (
	"fmt"
	"net/http"

	"wefthq.dev/weft/core/plugin"
)

// RegistryFetcher abstracts registry operations for testability.
// The default implementation delegates to plugin.RegistryClient.
type RegistryFetcher interface {
	FetchIndex() (*plugin.RegistryIndex, error)
	URL() string
}

// defaultRegistryFetcher wraps plugin.RegistryClient.
type defaultRegistryFetcher struct {
	client *plugin.RegistryClient
}

// NewRegistryFetcher creates a RegistryFetcher for the given URL.
// If url is empty, the default registry URL is used.
func NewRegistryFetcher(url string) RegistryFetcher {
	return &defaultRegistryFetcher{
		client: plugin.NewRegistryClient(url),
	}
}

func (f *defaultRegistryFetcher) FetchIndex() (*plugin.RegistryIndex, error) {
	return f.client.FetchIndex()
}

func (f *defaultRegistryFetcher) URL() string {
	return f.client.URL
}

// DownloadAndInstall fetches a plugin archive from the registry entry and
// installs it into pluginsDir. It delegates to plugin.Install for the actual
// download, checksum verification, and extraction.
func DownloadAndInstall(entry *plugin.RegistryEntry, pluginsDir string, httpClient *http.Client) error {
	if entry == nil {
		return fmt.Errorf("registry entry is nil")
	}
	return plugin.Install(entry, pluginsDir, httpClient)
}

// LookupPlugin finds a plugin in the index, optionally matching a specific version.
// Returns nil if no match is found.
func LookupPlugin(index *plugin.RegistryIndex, name, version string) *plugin.RegistryEntry {
	if version != "" {
		return index.LookupVersion(name, version)
	}
	return index.Lookup(name)
}
