package transport

import "encoding/json"

// Message type constants for the stdio protocol.
const (
	TypeRequest      = "request"
	TypeResponse     = "response"
	TypeProgress     = "progress"
	TypeInit         = "init"
	TypeInitResponse = "init_response"
	TypeShutdown     = "shutdown"
)

// MessageEnvelope is used to peek at the type field before full deserialization.
// Source of truth: specs/plugin/schemas/message_envelope.json.
type MessageEnvelope struct {
	Type string `json:"type"`
}

// InitMessage is sent from weft to a plugin after spawning to negotiate
// capabilities and protocol version.
// Source of truth: specs/plugin/schemas/init.json.
type InitMessage struct {
	Type            string          `json:"type"`
	ProtocolVersion string          `json:"protocol_version"`
	Capabilities    map[string]bool `json:"capabilities"`
}

// InitResponse is sent from a plugin in response to an InitMessage, declaring
// its identity and supported components.
// Source of truth: specs/plugin/schemas/init_response.json.
type InitResponse struct {
	DelegatedGateCredentialV1 bool     `json:"delegated_gate_credential_v1,omitempty"`
	Type                      string   `json:"type"`
	Name                      string   `json:"name"`
	Version                   string   `json:"version"`
	Components                []string `json:"components"`
	ProtocolVersion           string   `json:"protocol_version"`
}

// Request is sent from weft to a plugin to invoke a method on a component.
// Source of truth: specs/plugin/schemas/request.json.
// json envelope routed by (Component, Method); Params is opaque bytes deferred to the dispatcher.
type Request struct {
	Type      string          `json:"type"`
	Component string          `json:"component"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	RequestID string          `json:"request_id"`
	// Deadline bounds this invocation, independently of the opaque parameters.
	// Nonempty values use timefmt.Format (absolute UTC, nine fractional digits).
	Deadline       string          `json:"deadline,omitempty"`
	RuntimeContext json.RawMessage `json:"runtime_context,omitempty"`
}

// Response is sent from a plugin back to weft with the result of a request.
// Source of truth: specs/plugin/schemas/response.json.
type Response struct {
	Type      string          `json:"type"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *ProtocolError  `json:"error,omitempty"`
	RequestID string          `json:"request_id"`
}

// Progress is sent from a plugin during long-running operations to report
// progress.
// Source of truth: specs/plugin/schemas/progress.json.
type Progress struct {
	Type       string `json:"type"`
	Percentage int    `json:"percentage"`
	Message    string `json:"message"`
	RequestID  string `json:"request_id"`
}

// ShutdownMessage is sent from weft to request graceful plugin shutdown.
// Source of truth: specs/plugin/schemas/shutdown.json.
type ShutdownMessage struct {
	Type string `json:"type"`
}

// ProtocolError represents a structured error in a plugin protocol response.
// Source of truth: specs/plugin/schemas/protocol_error.json.
type ProtocolError struct {
	Code     string         `json:"code"`
	Message  string         `json:"message"`
	Details  map[string]any `json:"details,omitempty"`
	evidence errorWireEvidence
	// pluginOrigin records provenance only: the stdio reader decoded this error
	// from a plugin's response frame. It is NOT an authority signal; see
	// HasValidatedErrorEvidence for the trust decision.
	pluginOrigin bool
}

// MarkReceivedFromPlugin records that this error was decoded from a plugin's
// response frame. Only the stdio reader calls it. The marker is provenance, not
// authority, and never participates in wire or diagnostic rendering.
func (e *ProtocolError) MarkReceivedFromPlugin() {
	if e == nil {
		return
	}
	e.pluginOrigin = true
}

// ReceivedFromPlugin reports whether the stdio reader decoded this error from a
// plugin's response frame. Host-synthesised errors (timeouts, crashes, framing,
// router refusals) never carry the marker.
func (e *ProtocolError) ReceivedFromPlugin() bool {
	return e != nil && e.pluginOrigin
}

// Error implements the error interface for ProtocolError.
func (e *ProtocolError) Error() string {
	return e.Code + ": " + e.Message
}

// ErrorCode returns the protocol error code for machine-readable handling.
func (e *ProtocolError) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// ErrorKind returns the optional structured diagnostic class, not a policy decision.
func (e *ProtocolError) ErrorKind() string {
	if e == nil {
		return ""
	}
	kind, _ := e.Details["error_kind"].(string)
	return kind
}
