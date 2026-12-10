package transport

import "fmt"

// TransportKind identifies a plugin transport mode.
type TransportKind string

const (
	TransportStdio TransportKind = "stdio"
	TransportHTTP  TransportKind = "http"
)

// Manifest is the wire-layer subset of the full plugin.yaml schema. Canonical
// Go type is core/plugin.Manifest; canonical JSON Schema is
// specs/plugin/schemas/plugin-manifest.json. This struct carries ONLY fields a
// transport layer needs to spawn and handshake.
type Manifest struct {
	Name            string        `json:"name"`
	Version         string        `json:"version"`
	ProtocolVersion string        `json:"protocol_version,omitempty"`
	Transport       TransportKind `json:"transport"`
	Binary          string        `json:"binary,omitempty"`
	Endpoint        string        `json:"endpoint,omitempty"`
	Components      []string      `json:"components,omitempty"`
}

// Validate checks fields required by the selected transport.
func (m Manifest) Validate() error {
	if m.Name == "" {
		return fmt.Errorf("manifest: name is required")
	}
	if m.Version == "" {
		return fmt.Errorf("manifest: version is required")
	}
	if m.Transport != TransportStdio && m.Transport != TransportHTTP {
		return fmt.Errorf("manifest: transport must be %q or %q, got %q", TransportStdio, TransportHTTP, m.Transport)
	}
	if m.Transport == TransportStdio && m.Binary == "" {
		return fmt.Errorf("manifest: binary is required for stdio transport")
	}
	if m.Transport == TransportHTTP && m.Endpoint == "" {
		return fmt.Errorf("manifest: endpoint is required for http transport")
	}
	return nil
}
