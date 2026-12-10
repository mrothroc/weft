package transport

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	"wefthq.dev/weft/core/jsonstrict"
)

// GateExecutionCredential is request-local. Only WriteGateRequest emits its
// private members. Ordinary JSON and diagnostic formatting never include them.
type GateExecutionCredential struct {
	taskID string
	token  string
}

func NewGateExecutionCredential(taskID, token string) *GateExecutionCredential {
	return &GateExecutionCredential{taskID: taskID, token: token}
}

func (c GateExecutionCredential) TaskID() string   { return c.taskID }
func (c GateExecutionCredential) Token() string    { return c.token }
func (c GateExecutionCredential) String() string   { return "[execution credential]" }
func (c GateExecutionCredential) GoString() string { return c.String() }

// GateCredentialReader is supplied for a pool acquisition. It returns a
// request-local credential, the confirmed authority deadline and the context
// that closes when authority ends. An empty result conveys no live authority.
type GateCredentialReader func(context.Context) (*GateExecutionCredential, time.Time, context.Context, error)

// GateCredentialUnavailable is the hard refusal for a pool gate without live
// credential authority.
func GateCredentialUnavailable() *ProtocolError {
	return &ProtocolError{
		Code: "UNAUTHORIZED", Message: "a held pool lease with a delegated credential is required",
		Details: map[string]any{"error_kind": "worker_session_unavailable"},
	}
}

type requiredGateCredentialKey struct{}

// WithRequiredGateCredential records that the host entered a pool gate scope.
// The marker only denies a routed send when its pool reader is missing.
func WithRequiredGateCredential(ctx context.Context) context.Context {
	return context.WithValue(ctx, requiredGateCredentialKey{}, true)
}

// GateCredentialRequired reports this host-side requirement, independently of
// request data and the presence of a reader.
func GateCredentialRequired(ctx context.Context) bool {
	required, _ := ctx.Value(requiredGateCredentialKey{}).(bool)
	return required
}

type executionCredentialFields struct {
	TaskID string `json:"task_id"`
	Token  string `json:"token"`
}

type requestWithExecutionCredential struct {
	Request
	ExecutionCredential *executionCredentialFields `json:"execution_credential,omitempty"`
}

// WriteGateRequest adds credential metadata without modifying the ordinary request.
func WriteGateRequest(writer *Writer, request Request, credential *GateExecutionCredential) error {
	if credential == nil {
		return writer.WriteFrame(request)
	}
	if err := validateGateCredential(credential.taskID, credential.token); err != nil {
		return err
	}
	return writer.WriteFrame(requestWithExecutionCredential{
		Request:             request,
		ExecutionCredential: &executionCredentialFields{TaskID: credential.taskID, Token: credential.token},
	})
}

// DecodeGateRequest preserves ordinary envelope compatibility and requires a
// closed envelope and secret object when the negotiated extension is present.
func DecodeGateRequest(frame []byte, negotiated bool) (Request, *GateExecutionCredential, error) {
	var zero Request
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil || fields == nil {
		return zero, nil, invalidGateCredential()
	}
	for key := range fields {
		if !strings.EqualFold(key, "execution_credential") {
			continue
		}
		if key != "execution_credential" || !negotiated {
			return zero, nil, invalidGateCredential()
		}
		var request requestWithExecutionCredential
		if err := jsonstrict.Decode(frame, &request, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(DefaultMaxFrameBytes)); err != nil || request.ExecutionCredential == nil {
			return zero, nil, invalidGateCredential()
		}
		credential := request.ExecutionCredential
		if err := validateGateCredential(credential.TaskID, credential.Token); err != nil {
			return zero, nil, err
		}
		return request.Request, NewGateExecutionCredential(credential.TaskID, credential.Token), nil
	}
	var request Request
	if err := json.Unmarshal(frame, &request); err != nil {
		return zero, nil, invalidGateCredential()
	}
	return request, nil, nil
}

func invalidGateCredential() *ProtocolError {
	return &ProtocolError{Code: ProtocolCodeInvalidRequest, Message: "invalid delegated gate request"}
}

func validateGateCredential(taskID, token string) error {
	if strings.TrimSpace(taskID) == "" || strings.IndexFunc(taskID, unicode.IsControl) >= 0 {
		return invalidGateCredential()
	}
	return ValidateTaskToken(token, "gate_request")
}

// ValidateTaskToken checks transport-safe opaque text. Source names the boundary.
func ValidateTaskToken(token, source string) error {
	valid := len(token) >= 8 && len(token) <= 8192
	for i := 0; i < len(token) && valid; i++ {
		c := token[i]
		valid = c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
	}
	if valid {
		return nil
	}
	return &ProtocolError{Code: "INVALID_PARAMS", Message: "task token must contain 8 through 8192 ASCII letters, digits, periods, underscores or hyphens", Details: map[string]any{"error_kind": "invalid_task_token", "source": source}}
}
