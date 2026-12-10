// Package gatewire owns the review.evaluate request shared by hosts and providers.
package gatewire

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// Request is the closed routing envelope. The selected evaluator owns Payload.
type Request struct {
	GateName   string                 `json:"gate_name"`
	Type       string                 `json:"type"`
	ReviewKind string                 `json:"review_kind,omitempty"`
	Root       string                 `json:"root,omitempty"`
	Payload    json.RawMessage        `json:"project_data"` // purity-allow:provider-cloud-wire: canonical routed artifact field, with opaque evaluator-owned contents
	Focus      string                 `json:"focus,omitempty"`
	Disputes   []executor.GateDispute `json:"disputes,omitempty"`
}

var requestKeys = jsonstrict.KeysOf(reflect.TypeFor[Request]())

// DecodeRequest checks the wire envelope before evaluation.
func DecodeRequest(raw json.RawMessage) (Request, error) {
	return decodeRequest(raw, "")
}

// DecodeDirectRequest admits CLI evidence for the positional binding. A caller
// may omit gate_name and type, which are filled before the request is sent.
func DecodeDirectRequest(raw json.RawMessage, name string) (Request, error) {
	if strings.TrimSpace(name) == "" {
		return Request{}, invalidRequest("gate_name must be nonblank")
	}
	return decodeRequest(raw, name)
}

func decodeRequest(raw json.RawMessage, positionalName string) (Request, error) {
	if len(raw) > jsonstrict.OpenMaxBytes || !utf8.Valid(raw) {
		return Request{}, invalidRequest("gate request exceeds the JSON limit or is not valid UTF-8")
	}

	// Read keys before the typed decode can fold or overwrite them. Decode each
	// value as one JSON fragment so the evaluator still owns its payload keys.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return Request{}, invalidRequest("gate request must be a JSON object")
	}
	seen := make(map[string]bool, len(requestKeys))
	var disputes []executor.GateDispute
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !slices.Contains(requestKeys, key) || seen[key] {
			return Request{}, invalidRequest("gate request contains an unknown or duplicate field")
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return Request{}, invalidRequest("malformed gate request field")
		}
		switch key {
		case "root", "focus":
			if bytes.Equal(value, []byte("null")) {
				return Request{}, invalidRequest("root and focus must be strings when supplied")
			}
		case "disputes":
			disputes, err = DecodeDisputes(value)
			if err != nil {
				return Request{}, invalidRequest(err.Error())
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return Request{}, invalidRequest("malformed gate request object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Request{}, invalidRequest("gate request must contain exactly one JSON object")
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return Request{}, invalidRequest("gate request fields have invalid types")
	}
	req.Disputes = disputes
	if positionalName != "" {
		if seen["gate_name"] && req.GateName != positionalName {
			return Request{}, invalidRequest("gate_name conflicts with positional name")
		}
		req.GateName = positionalName
		if !seen["type"] {
			req.Type = positionalName
		}
	}
	if strings.TrimSpace(req.GateName) == "" || strings.TrimSpace(req.Type) == "" {
		return Request{}, invalidRequest("gate_name and type must be nonblank")
	}
	if seen["review_kind"] && (req.ReviewKind == "" || strings.TrimSpace(req.ReviewKind) != req.ReviewKind) {
		return Request{}, invalidRequest("review_kind must be a nonblank string without surrounding whitespace")
	}
	if req.Payload == nil {
		return Request{}, invalidRequest("gate request is missing its artifact field")
	}
	return req, nil
}

func invalidRequest(message string) error {
	return &transport.ProtocolError{
		Code:    transport.ProtocolCodeInvalid,
		Message: message,
		Details: map[string]any{"error_kind": "malformed_evidence"},
	}
}
