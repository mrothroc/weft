package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"syscall"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/internal/redaction"
)

const secretRedactionMarker = redaction.Marker

var secretEnvKeys = redaction.EnvKeys()

type secretValueRedactor = redaction.Matcher

func newSecretValueRedactor(env []string) *secretValueRedactor {
	return redaction.New(redaction.EnvValues(env)...)
}

// requestSecretInventory admits all applicable values before any request effect.
func requestSecretInventory(req *Request, env []string) (*redaction.Matcher, error) {
	values := requestSecretValues(req, env)
	if err := redaction.Issued.Admit(values...); err != nil {
		return nil, err
	}
	return redaction.Issued.Matcher(), nil
}

// Values applicable to one transport: both parent and overridden child secrets,
// plus the attested reference sent to this process. No destructive replacements
// occur until their union has been constructed.
func requestSecretValues(req *Request, env []string, credential ...*transport.GateExecutionCredential) []string {
	values := redaction.EnvValues(env)
	for _, secret := range credential {
		if secret != nil {
			values = append(values, secret.Token())
		}
	}
	if req != nil {
		var attested struct {
			LeaseRootContext *coreplugin.LeaseRootContext `json:"lease_root_context"`
		}
		if json.Unmarshal(req.Params, &attested) == nil && attested.LeaseRootContext != nil && attested.LeaseRootContext.Reference != "" {
			values = append(values, attested.LeaseRootContext.Reference)
		}
	}
	return values
}

func redactSecretValues(redactor *secretValueRedactor, s string) string {
	return redactor.ReplaceWithPolicy(s)
}

// sanitizePluginIngress is the shared host-side diagnostic policy. Backend
// adapters call it before exposing an outcome; successful payloads stay opaque.
// It never retains an untrusted error as an unwrap cause.
func sanitizePluginIngress(redactor *secretValueRedactor, response *Response, err error) (*Response, error) {
	if response != nil {
		copy := *response
		if response.Error != nil {
			copy.Error = sanitizeProtocolError(redactor, response.Error)
		}
		response = &copy
	}
	return response, sanitizePluginError(redactor, err)
}

func sanitizeProtocolError(redactor *secretValueRedactor, original *ProtocolError) *ProtocolError {
	if original == nil {
		return &ProtocolError{Code: "INTERNAL_ERROR", Message: "plugin diagnostic unavailable"}
	}
	copy := &ProtocolError{Code: redactSecretValues(redactor, original.Code), Message: redactSecretValues(redactor, original.Message)}
	if original.Details != nil {
		normalized, ok := sanitizeDiagnosticValue(redactor, original.Details)
		if details, valid := normalized.(map[string]any); ok && valid {
			copy.Details = details
		} else {
			copy.Message = "plugin diagnostic unavailable"
		}
	}
	// A terminal transport error can be broadcast to several pending callers.
	// Evidence consumption mutates its receiver, so consume a private value copy;
	// neither the shared original nor its raw snapshot enters the safe error.
	evidenceSource := *original
	evidenceSource.CopyValidatedErrorEvidence(copy, validateOriginalErrorResponse)
	return copy
}

func sanitizeDiagnosticValue(redactor *secretValueRedactor, value any) (safe any, ok bool) {
	// Custom marshalers execute plugin code. Never format or retain a panic value.
	defer func() {
		if recover() != nil {
			safe, ok = nil, false
		}
	}()
	// Validate representability/cycles before copying, but preserve decoded
	// numeric types and values rather than round-tripping them through JSON.
	if _, err := json.Marshal(value); err != nil {
		return nil, false
	}
	return redactDiagnosticTree(redactor, value), true
}

func redactDiagnosticTree(redactor *secretValueRedactor, value any) any {
	// Preserve unaffected scalar types, including named numbers and durations.
	if value == nil {
		return redactDiagnosticScalar(redactor, value)
	}
	if _, number := value.(json.Number); number {
		return redactDiagnosticScalar(redactor, value)
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return redactDiagnosticScalar(redactor, value)
	}
	switch v := value.(type) {
	case string:
		return redactSecretValues(redactor, v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[redactSecretValues(redactor, key)] = redactDiagnosticTree(redactor, item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactDiagnosticTree(redactor, item)
		}
		return out
	default:
		// Embedded handlers and log attributes can supply typed containers.
		// Normalize only these non-wire shapes to the same diagnostic tree.
		raw, err := json.Marshal(v)
		if err != nil {
			return "diagnostic unavailable"
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var normalized any
		if decoder.Decode(&normalized) != nil {
			return "diagnostic unavailable"
		}
		return redactDiagnosticTree(redactor, normalized)
	}
}

// A scalar must remain valid for both structured JSON and text diagnostics.
// Matching either rendering replaces the entire scalar with a safe string.
func diagnosticScalarReplacement(redactor *secretValueRedactor, value any) (string, bool) {
	// Nonfinite floats are valid slog values even when JSON cannot encode them.
	// Check their text rendering without changing an unaffected value's type.
	renderings := []string{fmt.Sprint(value)}
	if raw, err := json.Marshal(value); err == nil {
		renderings = append(renderings, string(raw))
	}
	for _, rendered := range renderings {
		if redactSecretValues(redactor, rendered) != rendered {
			return secretRedactionMarker, true
		}
	}
	return "", false
}

func redactDiagnosticScalar(redactor *secretValueRedactor, value any) any {
	if replacement, changed := diagnosticScalarReplacement(redactor, value); changed {
		return replacement
	}
	return value
}

type safePluginDiagnostic struct {
	text  string
	cause error
}

func (e *safePluginDiagnostic) Error() string { return e.text }
func (e *safePluginDiagnostic) Unwrap() error { return e.cause }

func sanitizePluginError(redactor *secretValueRedactor, err error) (safe error) {
	// Error, As and Unwrap methods can also panic, including on typed nils.
	defer func() {
		if recover() != nil {
			safe = errors.New("plugin diagnostic unavailable")
		}
	}()
	if err == nil {
		return nil
	}
	if pe, ok := err.(*ProtocolError); ok {
		return sanitizeProtocolError(redactor, pe)
	}
	var cause error
	var evaluation *gate.EvaluationError
	var protocol *ProtocolError
	var deadline *StdinDeadlineError
	if errors.As(err, &evaluation) {
		cause = &gate.EvaluationError{Reason: redactSecretValues(redactor, evaluation.Reason), Class: gate.UnavailabilityClass(redactSecretValues(redactor, string(evaluation.Class))), Err: sanitizePluginError(redactor, evaluation.Err)}
	} else if errors.As(err, &protocol) {
		cause = sanitizeProtocolError(redactor, protocol)
	} else if errors.As(err, &deadline) {
		cause = &StdinDeadlineError{Operation: redactSecretValues(redactor, deadline.Operation), Err: sanitizePluginError(redactor, deadline.Err)}
	}
	// Only host-owned identities survive. The original chain is never reachable.
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded, io.EOF, os.ErrClosed, os.ErrNoDeadline, syscall.EPIPE, ErrTransportClosed, ErrPluginEOF, ErrVersionMismatch, ErrHandshakeTimeout, ErrStartupTimeout, transport.ErrIncompatibleMajorVersion} {
		if errors.Is(err, sentinel) {
			cause = errors.Join(cause, sentinel)
		}
	}
	return &safePluginDiagnostic{text: redactSecretValues(redactor, err.Error()), cause: cause}
}

// NewSecretLogHandler wraps a host log sink with the same literal secret
// matcher as plugin diagnostics. Call before startup logging begins.
func NewSecretLogHandler(next slog.Handler, env []string) slog.Handler {
	matcher, err := redaction.Environment(env)
	return &secretLogHandler{next: next, redactor: matcher, admissionErr: err}
}

type secretLogBinding struct {
	group string
	attrs []slog.Attr
}
type secretLogHandler struct {
	next         slog.Handler
	redactor     *secretValueRedactor
	admissionErr error
	bindings     []secretLogBinding
}

func (h *secretLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}
func (h *secretLogHandler) Handle(ctx context.Context, record slog.Record) error {
	if h.admissionErr != nil {
		return h.admissionErr
	}
	copy := *h
	copy.redactor = redaction.Issued.Matcher()
	h = &copy
	next := h.next
	for _, binding := range h.bindings {
		if binding.attrs != nil {
			safe := make([]slog.Attr, len(binding.attrs))
			for n, a := range binding.attrs {
				safe[n] = h.attribute(a)
			}
			next = next.WithAttrs(safe)
		} else {
			next = next.WithGroup(redactSecretValues(h.redactor, binding.group))
		}
	}
	safe := slog.NewRecord(record.Time, record.Level, redactSecretValues(h.redactor, record.Message), record.PC)
	record.Attrs(func(a slog.Attr) bool { safe.AddAttrs(h.attribute(a)); return true })
	return next.Handle(ctx, safe)
}
func (h *secretLogHandler) attribute(a slog.Attr) slog.Attr {
	a.Key = redactSecretValues(h.redactor, a.Key)
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(redactSecretValues(h.redactor, v.String()))
	case slog.KindGroup:
		group := v.Group()
		attrs := make([]slog.Attr, len(group))
		for i, attr := range group {
			attrs[i] = h.attribute(attr)
		}
		a.Value = slog.GroupValue(attrs...)
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			a.Value = slog.StringValue(sanitizePluginError(h.redactor, err).Error())
		} else if value, ok := sanitizeDiagnosticValue(h.redactor, v.Any()); ok {
			a.Value = slog.AnyValue(value)
		} else {
			a.Value = slog.StringValue("diagnostic unavailable")
		}
	default:
		if replacement, changed := diagnosticScalarReplacement(h.redactor, v.Any()); changed {
			a.Value = slog.StringValue(replacement)
		} else {
			a.Value = v
		}
	}
	return a
}
func (h *secretLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	copy.bindings = append(append([]secretLogBinding(nil), h.bindings...), secretLogBinding{attrs: append([]slog.Attr{}, attrs...)})
	return &copy
}
func (h *secretLogHandler) WithGroup(name string) slog.Handler {
	copy := *h
	copy.bindings = append(append([]secretLogBinding(nil), h.bindings...), secretLogBinding{group: name})
	return &copy
}

// validateInheritedTaskToken rejects invalid presence without falling back to
// another credential or including the supplied value in diagnostics.
func validateInheritedTaskToken() error {
	if token, present := os.LookupEnv(coreplugin.TaskTokenEnvKey); present {
		if err := coreplugin.ValidateTaskToken(token, "environment"); err != nil {
			return err
		}
		return redaction.ValidateSecret(token)
	}
	return nil
}
func refuseHTTPTaskToken() error {
	if err := validateInheritedTaskToken(); err != nil {
		return err
	}
	if _, present := os.LookupEnv(coreplugin.TaskTokenEnvKey); present {
		return unsupportedHTTPTaskToken()
	}
	return nil
}
func unsupportedHTTPTaskToken() error {
	return &ProtocolError{Code: "FORBIDDEN", Message: "task-token authentication and issuance require stdio transport", Details: map[string]any{"error_kind": "task_token_transport_unsupported", "transport": "http"}}
}
