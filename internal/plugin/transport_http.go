package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/gate"
)

// methodToHTTP maps stdio method names to HTTP verbs.
var methodToHTTP = map[string]string{
	"evaluate":        "POST",
	"evaluate_stream": "POST",
	"get":             "GET",
	"list":            "GET",
	"create":          "POST",
	"update":          "PATCH",
	"delete":          "DELETE",
	"query":           "POST",
}

// httpStatusToErrorCode maps HTTP status codes to the canonical semantic
// protocol error codes. This is the ONE place a raw HTTP status is translated
// into the semantic vocabulary; everything downstream sees only the semantic
// code (never "HTTP_404"). Truly-unmapped statuses fall back to "HTTP_%d" at
// the call site, which is legitimate here because this IS the HTTP transport.
var httpStatusToErrorCode = map[int]string{
	// 400 must be INVALID_PARAMS (the canonical code), not "INVALID", so the
	// domain-layer mapper recognizes it — the prior "INVALID" silently fell
	// through to the raw-error default.
	http.StatusBadRequest:          ProtocolCodeInvalid,
	http.StatusUnauthorized:        ProtocolCodeUnauthorized,
	http.StatusForbidden:           ProtocolCodeForbidden,
	http.StatusNotFound:            ProtocolCodeNotFound,
	http.StatusConflict:            ProtocolCodeConflict,
	http.StatusInternalServerError: ProtocolCodeInternal,
	http.StatusBadGateway:          ProtocolCodePluginCrashed,
	http.StatusGatewayTimeout:      ProtocolCodeTimeout,
}

// HTTPTokenFunc returns a fresh auth token per-request. When set, it
// takes precedence over the static resolvedAuth headers for bearer auth.
// This enables auto-refresh via the caller's token source.
type HTTPTokenFunc func(ctx context.Context) (string, error)

// HTTPTransport communicates with a plugin over HTTP.
//
// Security note (CL5 R4 item 12 — SSRF triage, accepted as non-actionable):
// the endpoint is NOT attacker-controlled. It is sourced exclusively from a
// plugin manifest's `endpoint` field (internal/plugin/manager_load.go), which
// is operator-authored, operator-installed plugin configuration on the same
// trust tier as the operator's shell — the same operator who could already run
// `curl` against any host. There is no request-time, network-, or
// untrusted-user-supplied path that reaches this URL, so classic SSRF (an
// attacker steering the server to dial an internal address) does not apply.
// Adding loopback/allowlist confinement here would break the legitimate
// self-hosted-plugin use case (operators point weft at their own internal
// services) without closing a real attack surface. Revisit if the endpoint ever
// becomes settable from an untrusted source (e.g. a remote tenant request).
type HTTPTransport struct {
	requestAdmission func(*Request) error
	endpoint         string
	client           *http.Client
	requestTimeout   time.Duration
	// timeoutContext is an instance-local clock seam; nil uses the real clock.
	timeoutContext func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	auth           *resolvedAuth
	tokenFn        HTTPTokenFunc // per-request token provider (overrides static auth)
}

// NewHTTPTransport creates an HTTPTransport for the given endpoint.
func NewHTTPTransport(endpoint string, options ...HTTPTransportOption) *HTTPTransport {
	t := &HTTPTransport{
		endpoint:       strings.TrimRight(endpoint, "/"),
		client:         &http.Client{},
		requestTimeout: DefaultRecoveryConfig().RequestTimeout,
	}
	for _, option := range options {
		option(t)
	}
	return t
}

// NewHTTPTransportWithAuth creates an HTTPTransport with authentication.
func NewHTTPTransportWithAuth(endpoint string, auth *AuthConfig, consumesCredentials bool, options ...HTTPTransportOption) (*HTTPTransport, error) {
	ra, err := resolveAuth(auth, consumesCredentials)
	if err != nil {
		return nil, fmt.Errorf("resolving auth: %w", err)
	}
	t := NewHTTPTransport(endpoint, options...)
	t.auth = ra
	return t, nil
}

// SetTokenFunc sets a per-request token provider that overrides the static
// auth headers. Call this after construction when a plugin-owned or
// operation-owned token source should sign each request.
func (t *HTTPTransport) SetTokenFunc(fn HTTPTokenFunc) {
	t.tokenFn = fn
}

// Send maps a protocol Request to an HTTP request and returns the response.
func (t *HTTPTransport) Send(ctx context.Context, req *Request) (response *Response, resultErr error) {
	if t.requestAdmission != nil {
		if err := t.requestAdmission(req); err != nil {
			return nil, err
		}
	}
	caller := ctx
	limit, declared := requestLimit(ctx, req, t.requestTimeout)
	ctx, cancel := t.boundedContext(ctx, limit)
	defer cancel()
	if declared {
		defer func() {
			if resultErr != nil && caller.Err() == nil && ctx.Err() == context.DeadlineExceeded {
				resultErr = declaredDeadline(limit)
			}
		}()
	}
	if err := refusePrivateHTTP(ctx); err != nil {
		return nil, err
	}
	if err := refuseHTTPTaskToken(); err != nil {
		return nil, err
	}
	_, admissionErr := requestSecretInventory(req, os.Environ())
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer func() { response, resultErr = sanitizePluginIngress(redaction.Issued.Matcher(), response, resultErr) }()
	httpMethod := methodToHTTP[req.Method]
	if httpMethod == "" {
		httpMethod = "POST"
	}

	path := buildPath(req)
	url := t.endpoint + path

	var body io.Reader
	if httpMethod == "POST" || httpMethod == "PATCH" {
		body = bytes.NewReader(req.Params)
	}

	httpReq, err := http.NewRequestWithContext(ctx, httpMethod, url, body)
	if err != nil {
		return nil, fmt.Errorf("creating HTTP request: %w", err)
	}

	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Set("X-Request-ID", req.RequestID)

	t.applyRequestAuth(ctx, httpReq)

	httpResp, err := t.client.Do(httpReq)
	if err != nil {
		return nil, &gate.EvaluationError{Reason: "transport_failure", Err: fmt.Errorf("HTTP request failed: %w", err)}
	}
	defer httpResp.Body.Close()

	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, &gate.EvaluationError{Reason: "transport_failure", Err: fmt.Errorf("reading response body: %w", err)}
	}

	resp := &Response{
		Type:      TypeResponse,
		RequestID: httpResp.Header.Get("X-Request-ID"),
	}
	if resp.RequestID == "" {
		resp.RequestID = req.RequestID
	}

	if httpResp.StatusCode >= 400 {
		code := httpStatusToErrorCode[httpResp.StatusCode]
		if code == "" {
			code = fmt.Sprintf("HTTP_%d", httpResp.StatusCode)
		}
		resp.Error = &ProtocolError{
			Code:    code,
			Message: string(respBody),
		}
		return nil, resp.Error
	}

	resp.Result = json.RawMessage(respBody)
	return resp, nil
}

// Listen returns a closed channel — HTTP transport handles async messages via SendStream instead.
func (t *HTTPTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

// Close is a no-op for HTTP transports.
func (t *HTTPTransport) Close() error {
	return nil
}

func buildPath(req *Request) string {
	comp := url.PathEscape(req.Component)
	method := url.PathEscape(req.Method)
	switch req.Method {
	case "evaluate":
		return "/" + comp + "/evaluate"
	case "evaluate_stream":
		return "/" + comp + "/evaluate/stream"
	case "query":
		return "/" + comp + "/query"
	default:
		return "/" + comp + "/" + method
	}
}

// Compile-time check.
var _ Transport = (*HTTPTransport)(nil)

// HTTPTransportOption configures a transport before it is shared by callers.
type HTTPTransportOption func(*HTTPTransport)

// WithHTTPRequestTimeout sets the total request backstop, including body/SSE
// reads. The manager supplies the manifest-derived value; callers may bound
// individual operations more tightly through their context.
func WithHTTPRequestTimeout(timeout time.Duration) HTTPTransportOption {
	return func(t *HTTPTransport) {
		if timeout > 0 {
			t.requestTimeout = timeout
		}
	}
}

func (t *HTTPTransport) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return t.boundedContext(ctx, t.requestTimeout)
}
func (t *HTTPTransport) boundedContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = DefaultRecoveryConfig().RequestTimeout
	}
	if t.timeoutContext != nil {
		return t.timeoutContext(ctx, timeout)
	}
	return context.WithTimeout(ctx, timeout)
}

func (t *HTTPTransport) applyRequestAuth(ctx context.Context, httpReq *http.Request) {
	// Per-request token takes precedence over cached static auth.
	if t.tokenFn != nil {
		token, err := t.tokenFn(ctx)
		if err == nil && token != "" {
			httpReq.Header.Set("Authorization", "Bearer "+token)
			httpReq.Header.Set("X-BFF-Token", token)
		}
	} else {
		t.auth.apply(httpReq)
	}
}
