package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func bundledGateManifest(t *testing.T) *Manifest {
	t.Helper()
	data, err := os.ReadFile("bundled/staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func budgetRouter(m *Manifest, tr Transport) *ComponentRouter {
	pm := NewPluginManager()
	pm.plugins[m.Name] = &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: m, Source: SourceProject}, Transport: tr, State: StateActive, ActiveComps: map[string]bool{"gates": true}}
	return NewComponentRouter(pm)
}

func TestGateRequestLimitCoversDeclaredVerificationLimits(t *testing.T) {
	m := bundledGateManifest(t)
	rt, release := gatedBackstopTransport(t, RecoveryRequestTimeout(m))
	clock := &backstopClock{}
	rt.timeoutContext = clock.withTimeout
	router := budgetRouter(m, rt)
	received := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = WithProgress(ctx, func(s string) {
		if s == "received" {
			close(received)
		}
	})
	done := make(chan backstopResult, 1)
	go func() {
		req := slowSendRequest()
		req.Params = []byte(`{"gate_name":"verification","evidence_json":"{}"}`)
		reply, err := router.routeGate(ctx, "verification", req, nil)
		done <- backstopResult{reply, err}
	}()
	awaitBackstopSignal(t, received)
	const testLimit = 15 * time.Minute
	const build = 5 * time.Minute
	const base = 2*build + testLimit                    // materialize, rerun, go list
	const required = build + testLimit + base + 4*build // selection, policy before/after, overhead
	const outer = 77 * time.Minute
	if clock.timeout < required || clock.timeout != outer {
		t.Errorf("armed %v, need at least %v for verification, want %v with reserves", clock.timeout, required, outer)
	} else {
		clock.advance(t, required, outer)
	}
	release()
	if got := awaitBackstopResult(t, done); got.err != nil || got.response == nil {
		t.Fatalf("response: %+v", got)
	}
}

// Each request is held by the fake peer until the test releases it. Logical
// time advances past the legacy limit while another request is in flight.
func TestParallelGateRequestBudgets(t *testing.T) {
	const legacy = 16 * time.Minute
	const limit = 77 * time.Minute
	client := NewHTTPTransport("http://fixture.invalid", WithHTTPRequestTimeout(legacy))
	type barrier struct {
		clock   backstopClock
		entered chan string
		reply   chan string
	}
	type key struct{}
	client.timeoutContext = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		b := ctx.Value(key{}).(*barrier)
		bounded, cancel := b.clock.withTimeout(ctx, d)
		return context.WithValue(bounded, key{}, b), cancel
	}
	client.client.Transport = protocolOnlyRoundTrip(func(req *http.Request) (*http.Response, error) {
		b := req.Context().Value(key{}).(*barrier)
		b.entered <- req.Header.Get("X-Request-ID")
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case body := <-b.reply:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	})
	router := budgetRouter(bundledGateManifest(t), client)
	pinned := NewPinnedComponentRouter(router, []ComponentBinding{router.Binding("gates")}, func(string) error { return nil })
	type outcome struct {
		reply *GateEvaluation
		err   error
	}
	start := func(r *ComponentRouter, name string) (*barrier, <-chan outcome, string) {
		b := &barrier{entered: make(chan string, 1), reply: make(chan string, 1)}
		done := make(chan outcome, 1)
		go func() {
			reply, err := EvaluateGateComponent(context.WithValue(t.Context(), key{}, b), r, "gates", name, []byte("{}"))
			done <- outcome{reply, err}
		}()
		select {
		case id := <-b.entered:
			return b, done, id
		case result := <-done:
			t.Fatalf("early return: %+v %v", result.reply, result.err)
		case <-time.After(5 * time.Second):
			t.Fatal("missing admission")
		}
		return nil, nil, ""
	}
	slow, first, id := start(router, "verification")
	fast, second, peer := start(pinned, "verification")
	if id == "" || id == peer {
		t.Fatal("missing correlation")
	}
	slow.clock.advance(t, 65*time.Minute, limit)
	fast.clock.advance(t, 10*time.Minute, limit)
	fast.reply <- `{"passed":true,"gate_name":"verification","violations":[]}`
	if got := <-second; got.err != nil || !got.reply.Result.Passed {
		t.Fatalf("peer: %+v", got)
	}
	slow.reply <- `{"passed":false,"gate_name":"verification","violations":[],"reason":"Candidate test command timed out after 15m0s — go test -v ./..."}`
	if got := <-first; got.err != nil || got.reply.Result.Passed || !strings.Contains(got.reply.Result.Reason, "15m0s — go test") {
		t.Fatalf("lost test deadline: %+v", got)
	}
	stuck, last, _ := start(router, "verification")
	stuck.clock.advance(t, limit, limit)
	if got := <-last; !errors.Is(got.err, gate.ErrEvaluationBudgetExhausted) || gate.ClassifyEvaluationError(t.Context(), got.err) != "evaluation_deadline" {
		t.Fatalf("backstop: %v", got.err)
	}
}

func TestGateRequestLimitOptInOnly(t *testing.T) {
	for _, tc := range []struct {
		name, declared string
		want           time.Duration
	}{
		{"legacy", "", 10 * time.Minute}, {"small", "3m", 10 * time.Minute}, {"declared", "25m", 27 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := &Manifest{Name: "other", Bundle: &Bundle{Gates: []BundleGate{{Name: "custom", EvaluationTimeout: tc.declared}, {Name: "sibling"}}}}
			client := NewHTTPTransport("http://fixture.invalid")
			var armed time.Duration
			client.timeoutContext = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
				armed = d
				return context.WithCancel(ctx)
			}
			client.client.Transport = protocolOnlyRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			router := budgetRouter(manifest, client)
			for _, name := range []string{"custom", "sibling"} {
				req := &Request{Type: TypeRequest, Component: "gates", Method: "evaluate", RequestID: "id", Params: []byte("{}")}
				_, err := router.routeGate(t.Context(), name, req, nil)
				want := tc.want
				if name == "sibling" {
					want = 10 * time.Minute
				}
				if err != nil || armed != want {
					t.Fatalf("%s: armed=%s want=%s err=%v", name, armed, want, err)
				}
			}
		})
	}
}
func TestInvalidGateRequestLimit(t *testing.T) {
	for _, value := range []string{"0s", "-1s", "bad", "75m1ns", strings.Repeat("9", 21) + "h", ""} {
		b := &Bundle{Gates: []BundleGate{{Name: "custom", EvaluationTimeout: value, ValidateEvaluationPolicy: true}}}
		if err := validateBundle("bundle", "other", b, ComponentMap{}); err == nil || !strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), "1h15m") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestDeclaredGateProtocolRefusals(t *testing.T) {
	router := budgetRouter(bundledGateManifest(t), NewHTTPTransport("http://fixture.invalid"))
	for _, tc := range []struct {
		code, kind, reason string
		blocked            bool
	}{
		{"RESOURCE_EXHAUSTED", "gate_admission_busy", "provider_busy", false},
		{"RESOURCE_EXHAUSTED", "other", "", false},
		{"FORBIDDEN", "gate_drain_unconfirmed", "", true},
		{"FORBIDDEN", "other", "", false},
	} {
		pe := &ProtocolError{Code: tc.code, Details: map[string]any{"error_kind": tc.kind}}
		for _, send := range []bool{true, false} {
			err := normalizeDirectGateError(router, "gates", "verification", pe, send)
			var refusal interface{ GateInvocationRefusal() json.RawMessage }
			if errors.As(err, &refusal) != tc.blocked || gate.ClassifyEvaluationError(t.Context(), err) != tc.reason {
				t.Fatalf("%s: %v", tc.kind, err)
			}
			err = normalizeDirectGateError(router, "gates", "sibling", pe, send)
			if err != pe {
				t.Fatalf("undeclared gate changed: %v", err)
			}
		}
	}
}

func TestGateBudgetManifestCodecs(t *testing.T) {
	for _, value := range []string{`"75m"`, `"75m1ns"`, `"0s"`, `""`, `null`, `12`, `"5m","evaluation_timeout":"6m"`} {
		item := `{"name":"probe","evaluation_timeout":` + value + `,"validate_evaluation_policy":true}`
		_, jsonErr := ParsePackageManifest([]byte(`{"name":"sample","version":"1.0.0","entry_point":"fixture","bundle":{"gates":[` + item + `]}}`))
		_, yamlErr := ParseManifest([]byte("name: sample\nversion: 1.0.0\ntransport: stdio\nbinary: fixture\nbundle:\n  gates: [" + item + "]\n"))
		if valid := value == `"75m"`; (jsonErr == nil) != valid || (yamlErr == nil) != valid {
			t.Errorf("%s: JSON=%v YAML=%v", value, jsonErr, yamlErr)
		}
	}
}
