package provenance

import "sync"

// ProvenanceMetadata holds plugin-registered source classification rules.
type ProvenanceMetadata struct {
	// ProducerNames is the set of source strings that map to mode="local",
	// trust="deterministic". Keys are the normalised form (lowercase, "-" -> "_").
	ProducerNames map[string]struct{}
	// ReviewKinds maps lowercase substring to review kind label (e.g. "code" -> "code").
	ReviewKinds map[string]string
}

var registeredMeta struct {
	sync.RWMutex
	meta *ProvenanceMetadata
}

// RegisterMetadata registers plugin-supplied provenance classification rules.
func RegisterMetadata(meta *ProvenanceMetadata) {
	if meta == nil {
		return
	}
	registeredMeta.Lock()
	defer registeredMeta.Unlock()
	registeredMeta.meta = meta
}

func activeMetadata() *ProvenanceMetadata {
	registeredMeta.RLock()
	defer registeredMeta.RUnlock()
	return registeredMeta.meta
}

// ActiveMetadata returns the registered provenance metadata, or nil when none
// has been registered. The returned value is read-only.
func ActiveMetadata() *ProvenanceMetadata {
	return activeMetadata()
}
