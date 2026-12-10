package daemonproto

import (
	"crypto/ed25519"
	"encoding/json"
	"time"
)

const AdhocReferenceBootstrapEnv = "WEFT_ADHOC_REFERENCE_BOOTSTRAP"

// AdhocIssuerBootstrap is supplied by the host's authenticated session attachment,
// never an ordinary request or ambient caller configuration. It is public data.
type AdhocIssuerBootstrap struct {
	Version     int                             `json:"version"`
	Audience    string                          `json:"audience"`
	ClockSkewNS int64                           `json:"clock_skew_ns"`
	Keys        map[string]AdhocVerificationKey `json:"keys"`
}

func DecodeAdhocIssuerBootstrap(raw json.RawMessage) (AdhocIssuerBootstrap, error) {
	p, err := DecodeLifecycle[AdhocIssuerBootstrap](raw, func(value any) (bool, bool) {
		x, ok := value.(AdhocIssuerBootstrap)
		if !ok || x.Version != 1 || !adhocID(x.Audience) || x.ClockSkewNS < 0 || x.ClockSkewNS > int64(time.Hour) || len(x.Keys) == 0 {
			return false, ok
		}
		for id, key := range x.Keys {
			if !adhocID(id) || !adhocID(key.IssuerID) || !adhocID(key.IssuerEpoch) || key.Audience != x.Audience || len(key.PublicKey) != ed25519.PublicKeySize {
				return false, true
			}
		}
		return true, true
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	return p, nil
}
