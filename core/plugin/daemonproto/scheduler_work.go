package daemonproto

import "encoding/json"

// WorkItem is a provider-owned work description on the scheduler wire.
// Payload and Metadata retain their provider-defined meaning.
type WorkItem struct {
	Key      string            `json:"key"`
	Kind     string            `json:"kind"`
	Engine   string            `json:"engine,omitempty"`
	Priority int               `json:"priority"`
	Payload  json.RawMessage   `json:"payload"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// FrontierWindow carries an optional selection scope without queue policy.
type FrontierWindow struct {
	IDs []string `json:"ids,omitempty"`
}
