// Package dispatchoptions bounds opaque options supplied by dispatch callers and workspace uploaders.
package dispatchoptions

import (
	"encoding/json"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	Field           = "provider_options"
	ErrorKind       = "workspace_upload_options_invalid"
	CallerErrorKind = "provider_options_invalid"
	Shape           = "shape"
	Size            = "size"
	ReservedKey     = "reserved_key"
	CallerCollision = "caller_collision"

	maxKeys        = 64
	maxKeyBytes    = 128
	maxValueBytes  = 16 << 10
	maxObjectBytes = 64 << 10
)

// Refusal builds a non-retryable error using only host-owned diagnostics.
func Refusal(reason string) *transport.ProtocolError {
	var message string
	switch reason {
	case Size:
		message = "workspace upload provider options exceed a size limit; reduce the upload or caller options"
	case ReservedKey:
		message = "workspace upload provider options use a host-owned key; correct the upload provider"
	case CallerCollision:
		message = "workspace upload provider options overlap with caller options; supply each key once"
	default:
		reason = Shape
		message = "workspace upload response requires provider_options to be an object of string values with nonempty keys; correct the upload provider"
	}
	return daemonproto.ErrorWithKindAndReason(daemonproto.CodeInvalidParams, message, ErrorKind, reason)
}

// DecodeMember decodes a selected member of an already strictly validated
// result object. Missing and empty members supply no additional options.
func DecodeMember(raw json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxObjectBytes {
		return nil, Refusal(Size)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, Refusal(Shape)
	}
	if len(fields) == 0 {
		return nil, nil
	}
	if len(fields) > maxKeys {
		return nil, Refusal(Size)
	}
	options := make(map[string]string, len(fields))
	for key, field := range fields {
		var value *string
		if err := json.Unmarshal(field, &value); err != nil || value == nil {
			return nil, Refusal(Shape)
		}
		options[key] = *value
	}
	if err := Validate(options); err != nil {
		return nil, err
	}
	return options, nil
}

// Validate applies decoded string bounds and checks the object produced by
// the queue serializer, including folding collisions in typed maps.
func Validate(options map[string]string) error {
	if reason := invalidReason(options); reason != "" {
		return Refusal(reason)
	}
	return nil
}

// ValidateCaller applies the shared bounds with caller-facing diagnostics.
func ValidateCaller(options map[string]string) error {
	reason := invalidReason(options)
	if reason == "" {
		return nil
	}
	message := "invalid --provider-options / provider_options: use UTF-8 strings with nonempty keys and no case-folded key aliases"
	if reason == Size {
		message = "invalid --provider-options / provider_options: reduce the number or size of options"
	}
	return daemonproto.ErrorWithKindAndReason(daemonproto.CodeInvalidParams, message, CallerErrorKind, reason)
}

func invalidReason(options map[string]string) string {
	if len(options) > maxKeys {
		return Size
	}
	for key, value := range options {
		if len(key) > maxKeyBytes || len(value) > maxValueBytes {
			return Size
		}
		if key == "" || !utf8.ValidString(key) || !utf8.ValidString(value) {
			return Shape
		}
	}
	raw, err := json.Marshal(options)
	if err != nil {
		return Shape
	}
	if len(raw) > maxObjectBytes {
		return Size
	}
	if err := jsonstrict.Validate(raw); err != nil {
		return Shape
	}
	return ""
}
