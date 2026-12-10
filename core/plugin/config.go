package plugin

// ConfigSnapshot is the resolved configuration payload core sends to plugins.
//
// Keys are opaque strings owned by the plugin namespace. Core applies any
// precedence before constructing the snapshot; lookups are simple map reads.
type ConfigSnapshot struct {
	Strings      map[string]string   `json:"strings,omitempty"`
	StringSlices map[string][]string `json:"string_slices,omitempty"`
}

// NewConfigSnapshot returns a snapshot with defensive copies of all values.
func NewConfigSnapshot(strings map[string]string, stringSlices map[string][]string) ConfigSnapshot {
	snapshot := ConfigSnapshot{
		Strings:      make(map[string]string, len(strings)),
		StringSlices: make(map[string][]string, len(stringSlices)),
	}
	for key, value := range strings {
		snapshot.Strings[key] = value
	}
	for key, value := range stringSlices {
		snapshot.StringSlices[key] = append([]string(nil), value...)
	}
	return snapshot
}

// String returns the resolved string value for key, or "" when absent.
func (c ConfigSnapshot) String(key string) string {
	if c.Strings == nil {
		return ""
	}
	return c.Strings[key]
}

// StringSlice returns the resolved string slice value for key, or nil when
// absent. The returned slice is a copy and can be safely modified by callers.
func (c ConfigSnapshot) StringSlice(key string) []string {
	if c.StringSlices == nil {
		return nil
	}
	value, ok := c.StringSlices[key]
	if !ok {
		return nil
	}
	return append([]string(nil), value...)
}

// Has returns true when key is present as either a string or string slice.
func (c ConfigSnapshot) Has(key string) bool {
	if c.Strings != nil {
		if _, ok := c.Strings[key]; ok {
			return true
		}
	}
	if c.StringSlices != nil {
		if _, ok := c.StringSlices[key]; ok {
			return true
		}
	}
	return false
}
