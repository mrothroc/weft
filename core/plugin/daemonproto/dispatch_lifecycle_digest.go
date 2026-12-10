package daemonproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
)

// DispatchRequestDigest hashes the complete strictly validated JSON object,
// preserving numbers and sorting keys. It does not reuse queue digest policy.
func DispatchRequestDigest(raw json.RawMessage) (string, error) {
	if jsonstrict.Validate(raw, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)) != nil {
		return "", LifecycleInvalid("digest_original")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if decoder.Decode(&object) != nil || object == nil {
		return "", LifecycleInvalid("digest_object")
	}
	canonical, e := json.Marshal(object)
	if e != nil {
		return "", LifecycleInvalid("digest_encoding")
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}
func DispatchLifecycleCommandDigest(binding DispatchLifecycleBinding, command DispatchLifecycleCommand) (string, error) {
	if !ValidLifecycleBinding(binding) || !validLifecycleCommand(command) || (command.Kind == "reopen" || command.Kind == "restore") && binding.EscalationID == "" {
		return "", LifecycleInvalid("command")
	}
	raw, e := json.Marshal(struct {
		Version int                      `json:"version"`
		Binding DispatchLifecycleBinding `json:"binding"`
		Command DispatchLifecycleCommand `json:"command"`
	}{DispatchLifecycleVersion, binding, command})
	if e != nil {
		return "", LifecycleInvalid("command_encoding")
	}
	return DispatchRequestDigest(raw)
}
func DispatchAcceptanceDigest(binding DispatchLifecycleBinding, requestDigest string) (string, error) {
	if !ValidLifecycleBinding(binding) || !ValidLifecycleDigest(requestDigest) {
		return "", LifecycleInvalid("acceptance")
	}
	raw, e := json.Marshal(struct {
		Version       int                      `json:"version"`
		Binding       DispatchLifecycleBinding `json:"binding"`
		Kind          string                   `json:"kind"`
		RequestDigest string                   `json:"request_digest"`
	}{DispatchLifecycleVersion, binding, "acceptance", requestDigest})
	if e != nil {
		return "", LifecycleInvalid("acceptance_encoding")
	}
	return DispatchRequestDigest(raw)
}
