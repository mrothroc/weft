package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
)

const RuntimeContextVersion = 1

const maxRuntimeContextBytes = 64 << 10

type PluginIdentity struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
}

type CapabilityProvider struct {
	PluginIdentity
	Component string `json:"component"`
}

// RuntimeContext describes the host's admitted plugin topology for one request.
type RuntimeContext struct {
	Version         int                             `json:"version"`
	Recipient       PluginIdentity                  `json:"recipient"`
	ComponentOwners map[string]PluginIdentity       `json:"component_owners"`
	Capabilities    map[string][]CapabilityProvider `json:"capabilities"`
}

func validName(name string) bool {
	return utf8.ValidString(name) && strings.TrimSpace(name) != "" && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (identity PluginIdentity) valid() bool {
	switch identity.DiscoverySource {
	case "project", "user", "installed", "embedded", "bundled":
		return validName(identity.PluginID)
	default:
		return false
	}
}

// DecodeRuntimeContext checks the closed V1 payload independently of its envelope.
func DecodeRuntimeContext(raw json.RawMessage) (*RuntimeContext, error) {
	var value RuntimeContext
	if !utf8.Valid(raw) {
		return nil, invalidRuntimeContext("invalid UTF-8")
	}
	if err := jsonstrict.Decode(raw, &value, jsonstrict.WithMaxBytes(maxRuntimeContextBytes), jsonstrict.WithMaxDepth(8)); err != nil {
		return nil, invalidRuntimeContext("invalid payload")
	}
	if value.Version != RuntimeContextVersion || !value.Recipient.valid() || value.ComponentOwners == nil || value.Capabilities == nil {
		return nil, invalidRuntimeContext("unsupported version or incomplete payload")
	}
	for component, owner := range value.ComponentOwners {
		if !validName(component) || !owner.valid() {
			return nil, invalidRuntimeContext("invalid component owner")
		}
	}
	for name, providers := range value.Capabilities {
		if !validName(name) || len(providers) == 0 {
			return nil, invalidRuntimeContext("invalid capability entry")
		}
		seen := make(map[CapabilityProvider]bool, len(providers))
		for _, provider := range providers {
			if !provider.valid() || value.ComponentOwners[provider.Component] != provider.PluginIdentity || seen[provider] {
				return nil, invalidRuntimeContext("invalid or duplicate capability provider")
			}
			seen[provider] = true
		}
	}
	return &value, nil
}

func invalidRuntimeContext(reason string) error {
	return &ProtocolError{Code: ProtocolCodeInvalidRequest, Message: "runtime_context: " + reason}
}

// RequestRuntimeContext scans raw top-level keys before Request unmarshalling
// can collapse duplicate keys or accept a case-folded spelling.
func RequestRuntimeContext(frame []byte, negotiated bool) (json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(frame))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return nil, invalidRuntimeContext("invalid request object")
	}
	var raw json.RawMessage
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, invalidRuntimeContext("invalid request key")
		}
		key, ok := token.(string)
		if !ok {
			return nil, invalidRuntimeContext("invalid request key")
		}
		if strings.EqualFold(key, "runtime_context") {
			if key != "runtime_context" || raw != nil || !negotiated {
				return nil, invalidRuntimeContext("ambiguous key or unnegotiated field")
			}
			if err := d.Decode(&raw); err != nil {
				return nil, invalidRuntimeContext("invalid field value")
			}
			continue
		}
		var ignored json.RawMessage
		if err := d.Decode(&ignored); err != nil {
			return nil, invalidRuntimeContext("invalid request value")
		}
	}
	if close, err := d.Token(); err != nil || close != json.Delim('}') {
		return nil, invalidRuntimeContext("invalid request object")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, invalidRuntimeContext("unexpected trailing data")
	}
	return raw, nil
}

// SupportsRuntimeContext requires an explicit compatible minor on both ends.
func SupportsRuntimeContext(host, peer string) bool {
	return supportsRuntimeContext(host) && supportsRuntimeContext(peer)
}

func supportsRuntimeContext(version string) bool {
	parts := strings.Split(version, ".")
	if len(parts) < 2 || len(parts) > 3 || parts[0] != "1" {
		return false
	}
	for i, part := range parts[1:] {
		value, err := strconv.ParseUint(part, 10, 32)
		if err != nil || strconv.FormatUint(value, 10) != part || (i == 0 && value == 0) {
			return false
		}
	}
	return true
}

type runtimeContextKey struct{}

// WithRequestRuntimeContext validates the ingress snapshot and masks any
// snapshot inherited from an enclosing invocation.
func WithRequestRuntimeContext(parent context.Context, raw json.RawMessage) (context.Context, error) {
	var value *RuntimeContext
	if raw != nil {
		var err error
		value, err = DecodeRuntimeContext(raw)
		if err != nil {
			return nil, err
		}
	}
	return context.WithValue(parent, runtimeContextKey{}, value), nil
}

// RuntimeContextFromContext returns the validated, read-only request snapshot.
func RuntimeContextFromContext(ctx context.Context) (*RuntimeContext, error) {
	value, _ := ctx.Value(runtimeContextKey{}).(*RuntimeContext)
	if value == nil {
		return nil, errors.New("host runtime context unavailable; use a host and plugin transport that support runtime context")
	}
	return value, nil
}
