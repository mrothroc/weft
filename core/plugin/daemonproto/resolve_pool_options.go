package daemonproto

import (
	"encoding/json"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
)

const (
	MethodResolvePoolOptions     = "resolve_pool_options"
	CapabilityResolvePoolOptions = "daemon:resolve-pool-options-v1"
	ResolvePoolOptionsVersion    = 1

	maxPoolOptionKeys       = 64
	maxPoolOptionKeyBytes   = 128
	maxPoolOptionValueBytes = 16 << 10
	maxPoolOptionsBytes     = 64 << 10
)

// ResolvePoolOptionsParams carries opaque caller choices. Send {} for no options.
type ResolvePoolOptionsParams struct {
	Version         int               `json:"version"`
	Mode            string            `json:"mode"`
	ProviderOptions map[string]string `json:"provider_options"`
}

// ResolvePoolOptionsResult contains the complete map, including all caller entries.
type ResolvePoolOptionsResult struct {
	Version         int               `json:"version"`
	ProviderOptions map[string]string `json:"provider_options"`
}

func validPoolOptions(options map[string]string) bool {
	if options == nil || len(options) > maxPoolOptionKeys {
		return false
	}
	for k, v := range options {
		if k == "" || len(k) > maxPoolOptionKeyBytes || len(v) > maxPoolOptionValueBytes || !utf8.ValidString(k) || !utf8.ValidString(v) {
			return false
		}
	}
	// Check queue encoding (including escaping) and folded aliases even for
	// typed expectations that did not pass through a wire decoder.
	encoded, err := json.Marshal(options)
	return err == nil && len(encoded) <= maxPoolOptionsBytes && jsonstrict.Validate(encoded) == nil
}

func (p ResolvePoolOptionsParams) valid() bool {
	return p.Version == ResolvePoolOptionsVersion && ValidDispatchMode(p.Mode) && validPoolOptions(p.ProviderOptions)
}

// Only select the original member after strict decoding of the entire record.
// Re-encoding alone would lose padding and escape expansion on the wire.
func poolOptionsFit(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && len(fields["provider_options"]) <= maxPoolOptionsBytes
}

func DecodeResolvePoolOptionsParams(raw json.RawMessage) (ResolvePoolOptionsParams, error) {
	p, err := DecodeLifecycle[ResolvePoolOptionsParams](raw, func(value any) (bool, bool) {
		return value.(ResolvePoolOptionsParams).valid(), true
	})
	if err != nil {
		return ResolvePoolOptionsParams{}, err
	}
	if !poolOptionsFit(raw) {
		return ResolvePoolOptionsParams{}, LifecycleInvalid("size")
	}
	return p, nil
}

// DecodeResolvePoolOptionsResult binds the reply to the read-only snapshot
// sent with this call. Exact membership plus strict folded-key uniqueness
// prevents both renaming an entry and adding a second spelling alongside it.
func DecodeResolvePoolOptionsResult(raw json.RawMessage, expected ResolvePoolOptionsParams) (ResolvePoolOptionsResult, error) {
	r, err := DecodeLifecycle[ResolvePoolOptionsResult](raw, func(value any) (bool, bool) {
		result := value.(ResolvePoolOptionsResult)
		if !expected.valid() || result.Version != expected.Version || !validPoolOptions(result.ProviderOptions) {
			return false, true
		}
		for key, original := range expected.ProviderOptions {
			if v, ok := result.ProviderOptions[key]; !ok || v != original {
				return false, true
			}
		}
		return true, true
	})
	if err != nil {
		return ResolvePoolOptionsResult{}, err
	}
	if !poolOptionsFit(raw) {
		return ResolvePoolOptionsResult{}, LifecycleInvalid("size")
	}
	return r, nil
}
