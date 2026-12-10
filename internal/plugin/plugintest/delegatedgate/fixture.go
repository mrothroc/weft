// Package delegatedgate provides a reusable stdio gate and loopback issuer
// fixture with synthetic worker and session authentication.
package delegatedgate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/result"
)

const childMarker = "delegated-gate-fixture-child"
const sessionPrefix = "session:"
const sessionCookie = "fixture-provider-session"

type Endpoint struct {
	server        *httptest.Server
	revoked       atomic.Bool
	attempts      atomic.Int32
	authenticated atomic.Int32
	lastKind      atomic.Value
}

func NewEndpoint(t testing.TB, taskID, token string) *Endpoint {
	t.Helper()
	return newEndpoint(t, func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "Bearer "+token && r.Header.Get("X-Fixture-Task") == taskID
	})
}

func NewSessionEndpoint(t testing.TB) *Endpoint {
	t.Helper()
	return newEndpoint(t, func(r *http.Request) bool {
		cookie, err := r.Cookie("fixture_session")
		return err == nil && cookie.Value == sessionCookie && r.Header.Get("Authorization") == ""
	})
}

func newEndpoint(t testing.TB, authenticate func(*http.Request) bool) *Endpoint {
	t.Helper()
	fixture := &Endpoint{}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start delegated fixture loopback endpoint: %v", err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.attempts.Add(1)
		if fixture.revoked.Load() || !authenticate(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fixture.lastKind.Store(r.Header.Get("X-Fixture-Review-Kind"))
		fixture.authenticated.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	fixture.server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	fixture.server.Start()
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (e *Endpoint) URL() string          { return e.server.URL }
func (e *Endpoint) Attempts() int32      { return e.attempts.Load() }
func (e *Endpoint) Authenticated() int32 { return e.authenticated.Load() }
func (e *Endpoint) ReviewKind() string {
	kind, _ := e.lastKind.Load().(string)
	return kind
}

func (e *Endpoint) Revoke() { e.revoked.Store(true) }

// Lease supplies an acquisition-shaped reader with controllable local closure.
type Lease struct {
	credential *wire.GateExecutionCredential
	deadline   time.Time
	authority  context.Context
	close      context.CancelFunc
}

func NewLease(ctx context.Context, taskID, token string, deadline time.Time) *Lease {
	authority, closeLease := context.WithCancel(ctx)
	return &Lease{wire.NewGateExecutionCredential(taskID, token), deadline, authority, closeLease}
}

// Close simulates locally observed release or fencing. An elapsed deadline
// supplied to NewLease simulates expiry independently of a watchdog.
func (l *Lease) Close() { l.close() }
func (l *Lease) Reader() wire.GateCredentialReader {
	return func(ctx context.Context) (*wire.GateExecutionCredential, time.Time, context.Context, error) {
		if err := ctx.Err(); err != nil {
			return nil, time.Time{}, nil, err
		}
		if l.authority.Err() != nil || !time.Now().Before(l.deadline) {
			return nil, time.Time{}, nil, nil
		}
		return l.credential, l.deadline, l.authority, nil
	}
}

// SessionEndpoint selects provider-session mode in the fixture child.
func (e *Endpoint) SessionEndpoint() string { return sessionPrefix + e.URL() }

func Manifest(binary, gateName string) []byte {
	data, err := json.Marshal(map[string]any{
		"name": "delegated-fixture", "version": "1.0.0", "transport": "stdio", "binary": binary,
		"components": map[string]any{
			"review": map[string]any{
				"enabled": true, "handles_gate_types": []string{gateName},
				"config":                 map[string]any{"review_kind_by_type": map[string][]string{gateName: {"fixture-kind"}}},
				"delegated_gate_methods": []map[string]any{{"method": "evaluate", "gates": []string{gateName}}},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return data
}

func ChildArgs(testName, endpoint string) []string {
	return []string{"-test.run=^" + testName + "$", "--", childMarker, endpoint}
}

func ChildEndpoint(args []string) (string, bool) {
	if len(args) < 2 || args[len(args)-2] != childMarker {
		return "", false
	}
	return args[len(args)-1], true
}

func Serve(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, endpoint string) error {
	endpoint, sessionMode := strings.CutPrefix(endpoint, sessionPrefix)
	reader, writer := wire.NewReader(stdin), wire.NewWriter(stdout)
	frame, err := reader.ReadFrame()
	if err != nil {
		return err
	}
	var init wire.InitMessage
	if err := json.Unmarshal(frame, &init); err != nil || init.Type != wire.TypeInit {
		return errors.New("fixture expected init")
	}
	support := init.Capabilities[wire.CapDelegatedGateCredentialV1]
	if err := writer.WriteFrame(wire.InitResponse{
		Type: wire.TypeInitResponse, Name: "delegated-fixture", Version: "1.0.0",
		Components: []string{"review"}, ProtocolVersion: wire.ProtocolVersion, DelegatedGateCredentialV1: support,
	}); err != nil {
		return err
	}
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if kind, err := reader.PeekType(frame); err == nil && kind == wire.TypeShutdown {
			return nil
		}
		req, credential, err := wire.DecodeGateRequest(frame, support)
		if err != nil {
			return err
		}
		var response wire.Response
		if sessionMode {
			response, err = evaluateSession(ctx, frame, req, endpoint)
		} else {
			response, err = evaluate(ctx, req, credential, endpoint, writer, stderr)
		}
		if err != nil {
			return err
		}
		if err := writer.WriteFrame(response); err != nil {
			return err
		}
	}
}

func evaluate(ctx context.Context, req wire.Request, credential *wire.GateExecutionCredential, endpoint string, writer *wire.Writer, stderr io.Writer) (wire.Response, error) {
	response := wire.Response{Type: wire.TypeResponse, RequestID: req.RequestID}
	name, err := requestGateName(req.Params)
	if err != nil {
		return wire.Response{}, err
	}
	if name == "ordinary" && credential == nil {
		return passingResponse(req.RequestID, name)
	}
	if credential == nil || name == "ordinary" {
		response.Error = &wire.ProtocolError{Code: "UNAUTHORIZED", Message: "fixture requires the declared acquisition credential", Details: map[string]any{"error_kind": "worker_session_unavailable"}}
		return response, nil
	}
	token := credential.Token()
	ordinary, err := json.Marshal(req)
	if err != nil || strings.Contains(string(ordinary), token) || strings.Contains(strings.Join(os.Args, "\x00"), token) || strings.Contains(strings.Join(os.Environ(), "\x00"), token) {
		return wire.Response{}, errors.New("fixture observed credential outside its private field")
	}
	// The diagnostic-only case exercises redaction without a service. The
	// authentication case always uses the loopback endpoint.
	if endpoint != "" || name != "diagnostic" {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return wire.Response{}, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("X-Fixture-Task", credential.TaskID())
		request.Header.Set("X-Fixture-Review-Kind", requestReviewKind(req.Params))
		client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second}
		defer client.CloseIdleConnections()
		receipt, err := client.Do(request)
		if err != nil {
			return wire.Response{}, err
		}
		_ = receipt.Body.Close()
		if receipt.StatusCode != http.StatusNoContent {
			response.Error = &wire.ProtocolError{Code: "UNAUTHORIZED", Message: "fixture acquisition is unavailable", Details: map[string]any{"error_kind": "worker_session_unavailable"}}
			return response, nil
		}
	}
	if name == "diagnostic" {
		if err := writer.WriteFrame(wire.Progress{Type: wire.TypeProgress, RequestID: req.RequestID, Message: "fixture progress " + token}); err != nil {
			return wire.Response{}, err
		}
		mid := len(token) / 2
		if _, err := io.WriteString(stderr, "fixture stderr "+token[:mid]); err != nil {
			return wire.Response{}, err
		}
		if _, err := io.WriteString(stderr, token[mid:]+"\n"); err != nil {
			return wire.Response{}, err
		}
		response.Error = &wire.ProtocolError{Code: "FORBIDDEN", Message: "fixture refused " + token, Details: map[string]any{"error_kind": "fixture_diagnostic", "nested": []string{token, "kept"}}}
		return response, nil
	}
	return passingResponse(req.RequestID, name)
}

func requestReviewKind(raw json.RawMessage) string {
	var input struct {
		Kind string `json:"review_kind"`
	}
	_ = json.Unmarshal(raw, &input)
	return input.Kind
}

func evaluateSession(ctx context.Context, frame []byte, req wire.Request, endpoint string) (wire.Response, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil {
		return wire.Response{}, err
	}
	for key := range fields {
		if strings.EqualFold(key, "execution_credential") {
			return wire.Response{}, errors.New("session fixture received an execution credential field")
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return wire.Response{}, err
	}
	request.Header.Set("X-Fixture-Review-Kind", requestReviewKind(req.Params))
	request.AddCookie(&http.Cookie{Name: "fixture_session", Value: sessionCookie})
	client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	receipt, err := client.Do(request)
	if err != nil {
		return wire.Response{}, err
	}
	_ = receipt.Body.Close()
	if receipt.StatusCode != http.StatusNoContent {
		return wire.Response{}, errors.New("fixture provider session was refused")
	}
	name, err := requestGateName(req.Params)
	if err != nil {
		return wire.Response{}, err
	}
	return passingResponse(req.RequestID, name)
}

func requestGateName(params json.RawMessage) (string, error) {
	var identity struct {
		GateName string `json:"gate_name"`
	}
	if err := json.Unmarshal(params, &identity); err != nil {
		return "", err
	}
	return identity.GateName, nil
}

func passingResponse(requestID, name string) (wire.Response, error) {
	raw, err := json.Marshal(result.Result{Passed: true, GateName: name})
	if err != nil {
		return wire.Response{}, err
	}
	return wire.Response{Type: wire.TypeResponse, RequestID: requestID, Result: raw}, nil
}
