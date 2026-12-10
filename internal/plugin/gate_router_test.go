package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/gatewire"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
)

func gateRouterFixtureManifest(name string) *Manifest {
	rules := map[string][]string{}
	for _, selector := range []string{"plan-review", "code-review", "code_review", "code", "quality", "minimal", "verification", "llm_review"} {
		rules[selector] = []string{"fixture-kind"}
	}
	return &Manifest{Name: name, Components: NewComponentMap(map[string]*Component{
		"review": {Enabled: true, Config: map[string]any{"review_kind_by_type": rules}},
	})}
}

type recordingGateTransport struct {
	lastReq *Request
	result  coreresult.Result
	// err, when set, is returned as the response's ProtocolError instead of a
	// result. It lets a test exercise the router's error-propagation path.
	err *ProtocolError
}

func (r *recordingGateTransport) Send(_ context.Context, req *Request) (*Response, error) {
	r.lastReq = req
	if r.err != nil {
		return &Response{Type: TypeResponse, Error: r.err, RequestID: req.RequestID}, nil
	}
	result := r.result
	if result.GateName == "" {
		var params gatewire.Request
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		result = coreresult.Result{Passed: true, GateName: params.GateName, Reason: "ok"}
	}
	resultBody, _ := json.Marshal(result)
	return &Response{Type: TypeResponse, Result: resultBody, RequestID: req.RequestID}, nil
}

func (r *recordingGateTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (r *recordingGateTransport) Close() error { return nil }

func TestProcessGateRouter_EvaluateGate_SendsReviewComponent(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}

	router := NewProcessGateRouter(NewComponentRouter(pm))

	_, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
		GateName: "plan-review",
		Artifact: map[string]any{"root": t.TempDir()},
	})
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	if transport.lastReq == nil {
		t.Fatal("transport received no request")
	}
	if transport.lastReq.Component != "review" {
		t.Errorf("Component = %q, want %q", transport.lastReq.Component, "review")
	}
	if transport.lastReq.Method != "evaluate" {
		t.Errorf("Method = %q, want %q", transport.lastReq.Method, "evaluate")
	}
}

func TestProcessGateRouter_EvaluateGate_ForwardsOpaqueInput(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	artifact := map[string]any{
		"files": []any{
			map[string]any{"path": "a.go", "content": "package a"},
		},
		"guidance": "review this exact payload",
	}
	if _, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
		GateName: "code-review",
		Artifact: artifact,
	}); err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}

	var sent gatewire.Request
	if err := json.Unmarshal(transport.lastReq.Params, &sent); err != nil {
		t.Fatalf("decode gate request: %v", err)
	}
	if sent.GateName != "code-review" {
		t.Fatalf("GateName = %q, want code-review", sent.GateName)
	}
	var got map[string]any
	if err := json.Unmarshal(sent.Payload, &got); err != nil {
		t.Fatalf("decode opaque input: %v", err)
	}
	if got["guidance"] != "review this exact payload" {
		t.Fatalf("input guidance = %v, want original payload", got["guidance"])
	}
}

func TestProcessGateRouter_EvaluateGate_ForwardsReviewTypeAndRoot(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))
	canonicalCodeGate := strings.ReplaceAll("code-review", "-", "_")

	if _, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
		GateName:   canonicalCodeGate,
		ReviewType: "code",
		Root:       "/workspace/repo",
		Artifact:   map[string]any{"files": []any{}},
	}); err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}

	var sent gatewire.Request
	if err := json.Unmarshal(transport.lastReq.Params, &sent); err != nil {
		t.Fatalf("decode gate request: %v", err)
	}
	if sent.GateName != canonicalCodeGate {
		t.Fatalf("GateName = %q, want %q", sent.GateName, canonicalCodeGate)
	}
	if sent.Type != "code" {
		t.Fatalf("Type = %q, want code", sent.Type)
	}
	if sent.Root != "/workspace/repo" {
		t.Fatalf("Root = %q, want /workspace/repo", sent.Root)
	}
}

func TestProcessGateRouter_EvaluateGate_DecodesNeutralResult(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{
		result: coreresult.Result{
			Passed:   false,
			GateName: "quality",
			Reason:   "missing evidence",
			Violations: []coreresult.Violation{{
				Type:        "evidence",
				Description: "missing test evidence",
				Severity:    "HIGH",
			}},
			Details: json.RawMessage(`{"plugin":"owned"}`),
		},
	}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	got, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "quality"})
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	if got.Passed {
		t.Fatal("Passed = true, want false")
	}
	if got.GateName != "quality" || got.Reason != "missing evidence" {
		t.Fatalf("result = %+v, want neutral result from plugin", got)
	}
	if string(got.Details) != `{"plugin":"owned"}` {
		t.Fatalf("Details = %s, want plugin-owned payload preserved", got.Details)
	}
}

func TestProcessGateRouter_HasReviewProvider(t *testing.T) {
	t.Run("true when a plugin declares review active", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["provider"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
			Transport:   &recordingGateTransport{},
			State:       StateActive,
			ActiveComps: map[string]bool{"review": true},
		}
		router := NewProcessGateRouter(NewComponentRouter(pm))
		if !router.HasReviewProvider() {
			t.Error("HasReviewProvider() = false, want true")
		}
	})

	t.Run("false when no plugin declares review active", func(t *testing.T) {
		pm := NewPluginManager()
		router := NewProcessGateRouter(NewComponentRouter(pm))
		if router.HasReviewProvider() {
			t.Error("HasReviewProvider() = true, want false")
		}
	})

	t.Run("false when plugins declare only gates, not review", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["weft-local"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "weft-local"}, Source: SourceEmbedded},
			Transport:   &recordingGateTransport{},
			State:       StateActive,
			ActiveComps: map[string]bool{"gates": true},
		}
		router := NewProcessGateRouter(NewComponentRouter(pm))
		if router.HasReviewProvider() {
			t.Error("HasReviewProvider() = true, want false")
		}
	})
}

// TestProcessGateRouter_EvaluateGate_PassesThroughCloudEnvelope is the
// round-trip parity test added when the Details-promotion shim was retired.
// With the cloud plugin now emitting the canonical coreresult.Result envelope
// (rich gate.Result payload under Details), the router's job is just to
// unmarshal — no recovery step. This test fixtures a cloud-style envelope
// and asserts:
//
//   - The neutral fields (Passed, GateName, Reason, Violations) round-trip.
//   - Details survives byte-for-byte so downstream readers
//     (extractSourceSHAFromDetails, review.FromCoreResult) keep working.
//   - The top-level `source_sha` probe (the stale-snapshot detection signal)
//     finds the SHA via the Details payload.
func TestProcessGateRouter_EvaluateGate_PassesThroughCloudEnvelope(t *testing.T) {
	// Mirror the cloud plugin's wire shape: coreresult.Result envelope
	// with the rich gate.Result payload under Details.
	richDetails := json.RawMessage(`{
		"source":"cloud:code-review",
		"score":72.5,
		"disposition":"NEEDS_REVISION",
		"findings":[{"severity":"HIGH","category":"completeness","message":"missing test"}],
		"in_scope_summary":"one HIGH finding",
		"source_sha":"deadbeef0000"
	}`)
	envelope := coreresult.Result{
		Passed:   false,
		GateName: "code-review",
		Reason:   "one HIGH finding",
		Violations: []coreresult.Violation{{
			Type:        "completeness",
			Description: "missing test",
			Severity:    "HIGH",
		}},
		Details: richDetails,
	}

	pm := NewPluginManager()
	transport := &recordingGateTransport{result: envelope}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	got, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "code-review"})
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	if got.Passed {
		t.Errorf("Passed = true, want false")
	}
	if got.GateName != "code-review" {
		t.Errorf("GateName = %q, want code-review", got.GateName)
	}
	if got.Reason != "one HIGH finding" {
		t.Errorf("Reason = %q, want \"one HIGH finding\"", got.Reason)
	}
	if len(got.Violations) != 1 {
		t.Fatalf("Violations = %d, want 1", len(got.Violations))
	}
	if got.Violations[0].Severity != "HIGH" {
		t.Errorf("violation severity = %q, want HIGH", got.Violations[0].Severity)
	}
	// Details survives — the rich payload is reachable for downstream
	// consumers (review.FromCoreResult, source_sha probe).
	if len(got.Details) == 0 {
		t.Fatal("Details = empty, want preserved cloud payload")
	}

	// The SHA probe shape the CLI uses to detect stale-snapshot drift.
	var shaProbe struct {
		SourceSHA string `json:"source_sha,omitempty"`
	}
	if err := json.Unmarshal(got.Details, &shaProbe); err != nil {
		t.Fatalf("decode SHA probe: %v", err)
	}
	if shaProbe.SourceSHA != "deadbeef0000" {
		t.Errorf("SHA probe = %q, want deadbeef0000 (extractable from Details)", shaProbe.SourceSHA)
	}

	// The disposition probe shape downstream readers use.
	var dispProbe struct {
		Disposition string `json:"disposition,omitempty"`
	}
	if err := json.Unmarshal(got.Details, &dispProbe); err != nil {
		t.Fatalf("decode disposition probe: %v", err)
	}
	if dispProbe.Disposition != "NEEDS_REVISION" {
		t.Errorf("disposition probe = %q, want NEEDS_REVISION", dispProbe.Disposition)
	}
}

// TestProcessGateRouter_EvaluateGate_NoShimSyntheticDetails locks down the
// shim retirement: when a plugin emits a coreresult.Result envelope with
// Details empty (the legitimate neutral-only case), the router MUST NOT
// fabricate Details from the raw bytes. An earlier promotion shim did this;
// retiring it means Details stays empty when the producer intended that.
// Downstream consumers handle the empty case explicitly (review.FromCoreResult
// returns an error; extractSourceSHAFromDetails returns "").
func TestProcessGateRouter_EvaluateGate_NoShimSyntheticDetails(t *testing.T) {
	envelope := coreresult.Result{
		Passed:   true,
		GateName: "minimal",
		Reason:   "neutral only — no rich DTO",
	}
	pm := NewPluginManager()
	transport := &recordingGateTransport{result: envelope}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	got, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "minimal"})
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	if !got.Passed {
		t.Errorf("Passed = false, want true")
	}
	if len(got.Details) != 0 {
		t.Errorf("Details = %s, want empty (no shim should synthesize it)", got.Details)
	}
}

// TestProcessGateRouter_EvaluateGate_PreEnvelopeReturnsBehindVersionError
// guards the envelope rollout contract: if an old cloud plugin (pre-envelope
// emitter) responds with the raw gate.Result wire shape, the router MUST
// surface an explicit "behind expected version" error so the operator sees
// the version skew immediately. Silent decode into a zero-value envelope
// would let downstream code synthesize NEEDS_REVISION and hide the real
// cause.
//
// Regression test for a code-review HIGH finding on rollout-window skew.
func TestProcessGateRouter_EvaluateGate_PreEnvelopeReturnsBehindVersionError(t *testing.T) {
	// Pre-envelope cloud response shape — rich gate.Result at the root.
	preEnvelope := json.RawMessage(`{
		"source":"cloud:code-review",
		"score":85.0,
		"disposition":"APPROVED",
		"findings":[],
		"summary":"All good",
		"source_sha":"deadbeef"
	}`)

	pm := NewPluginManager()
	transport := &rawJSONTransport{raw: preEnvelope}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	_, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "code-review"})
	if err == nil {
		t.Fatal("expected error for pre-envelope cloud response, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "behind the expected version") {
		t.Errorf("error %q missing 'behind the expected version' phrasing", msg)
	}
	if !strings.Contains(msg, "missing the required coreresult envelope") {
		t.Errorf("error %q missing expected envelope error phrasing", msg)
	}
}

// rawJSONTransport returns a fixed JSON byte slice as the gate response,
// bypassing the recordingGateTransport's coreresult marshal step. Used to
// fixture pre-envelope cloud responses that the recording transport (which
// always marshals coreresult.Result) cannot produce.
type rawJSONTransport struct {
	raw json.RawMessage
}

func (r *rawJSONTransport) Send(_ context.Context, req *Request) (*Response, error) {
	return &Response{Type: TypeResponse, Result: r.raw, RequestID: req.RequestID}, nil
}

func (r *rawJSONTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (r *rawJSONTransport) Close() error { return nil }

func TestProcessGateRouter_NoProviderReportsReviewComponent(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["weft-local"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "weft-local"}, Source: SourceEmbedded},
		Transport:   &recordingGateTransport{},
		State:       StateActive,
		ActiveComps: map[string]bool{"gates": true},
	}

	router := NewProcessGateRouter(NewComponentRouter(pm))
	if router.HasReviewProvider() {
		t.Fatal("HasReviewProvider() = true, want false")
	}

	_, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
		GateName: "plan-review",
		Artifact: map[string]any{"root": t.TempDir()},
	})
	if err == nil {
		t.Fatal("expected error when no review provider is active")
	}
	got := err.Error()
	if !strings.Contains(got, `no active plugin provides component "review"`) {
		t.Errorf("error = %q, want to contain review provider miss", got)
	}
	if strings.Contains(got, "no handler registered for gates/evaluate") {
		t.Errorf("error = %q, must not contain stale gates/evaluate routing error", got)
	}
}

// TestProcessGateRouter_EvaluateGate_FocusThreadedFromContext verifies that
// when a review focus is set on the context via WithReviewFocus, it is
// forwarded onto the gatewire.Request.Focus field and thus included in the
// params JSON sent to the cloud plugin.
func TestProcessGateRouter_EvaluateGate_FocusThreadedFromContext(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	ctx := WithReviewFocus(context.Background(), "security")
	if _, err := router.EvaluateGate(ctx, &process.GateRouteRequest{
		GateName: "code-review",
		Artifact: map[string]any{"files": []any{}},
	}); err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}

	var sent gatewire.Request
	if err := json.Unmarshal(transport.lastReq.Params, &sent); err != nil {
		t.Fatalf("decode gate request: %v", err)
	}
	if sent.Focus != "security" {
		t.Errorf("envelope.Focus = %q, want %q", sent.Focus, "security")
	}
}

// TestProcessGateRouter_EvaluateGate_NoFocusWhenAbsent verifies that when no
// focus is set on the context, the gatewire.Request.Focus field is empty and
// the wire bytes do NOT contain a "focus" key (omitempty behaviour).
func TestProcessGateRouter_EvaluateGate_NoFocusWhenAbsent(t *testing.T) {
	pm := NewPluginManager()
	transport := &recordingGateTransport{}
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))

	// No WithReviewFocus on context.
	if _, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
		GateName: "code-review",
		Artifact: map[string]any{"files": []any{}},
	}); err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}

	var sent gatewire.Request
	if err := json.Unmarshal(transport.lastReq.Params, &sent); err != nil {
		t.Fatalf("decode gate request: %v", err)
	}
	if sent.Focus != "" {
		t.Errorf("envelope.Focus = %q, want empty string when focus not set", sent.Focus)
	}
	// Assert omitempty: raw bytes must not contain the "focus" key at all.
	if strings.Contains(string(transport.lastReq.Params), `"focus"`) {
		t.Errorf("wire bytes should not contain %q when focus is absent; got: %s",
			`"focus"`, string(transport.lastReq.Params))
	}
}

// Exercise the HTTP provider bytes without normalizing them through a map.
func TestProcessGateRouter_HTTPReviewIdentityAndStrictJSON(t *testing.T) {
	for _, tc := range []struct {
		name, body, message, rule string
	}{
		{name: "different_identity", body: `{"passed":true,"gate_name":"llm_review","violations":[]}`, message: "provider result gate identity differs from request"},
		{name: "echoed_identity"},
		{name: "empty_identity", body: `{"passed":true,"gate_name":"","violations":[]}`, message: "gate result requires gate_name"},
		{name: "unknown", body: `{"passed":false,"gate_name":"llm_review","extra":true}`, rule: "unknown_field"},
		{name: "duplicate", body: `{"passed":false,"passed":true,"gate_name":"llm_review"}`, rule: "exact_duplicate"},
		{name: "case_variant", body: `{"passed":false,"Passed":true,"gate_name":"llm_review"}`, rule: "fold_duplicate"},
		{name: "wrong_case", body: `{"Passed":false,"gate_name":"llm_review"}`, rule: "field_case"},
		{name: "trailing_value", body: `{"passed":false,"gate_name":"llm_review"} {}`, rule: "single_value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan gatewire.Request, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/review/evaluate" {
					http.Error(w, "unexpected review route", http.StatusBadRequest)
					return
				}
				var request gatewire.Request
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				requests <- request
				w.Header().Set("Content-Type", "application/json")
				if tc.body == "" {
					_ = json.NewEncoder(w).Encode(coreresult.Result{Passed: true, GateName: request.GateName})
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			pm := NewPluginManager()
			pm.plugins["provider"] = &ManagedPlugin{
				Discovered: DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
				Transport:  NewHTTPTransport(server.URL), State: StateActive,
				ActiveComps: map[string]bool{"review": true},
			}
			router := NewProcessGateRouter(NewComponentRouter(pm))
			ctx := WithReviewRoute(t.Context(), ReviewRoute{Type: "llm_review"})
			got, err := router.EvaluateGate(ctx, &process.GateRouteRequest{
				GateName: "verification", ReviewType: "quality", Artifact: map[string]any{"task": "fixture"},
			})
			select {
			case request := <-requests:
				if request.GateName != "verification" || request.Type != "llm_review" {
					t.Fatalf("request gate_name=%q type=%q, want verification and llm_review", request.GateName, request.Type)
				}
			default:
				t.Fatal("provider received no decoded request")
			}
			switch {
			case tc.rule != "":
				var protocol *ProtocolError
				if got != nil || !errors.As(err, &protocol) || protocol.Code != "INVALID_RESULT" || protocol.Details["error_kind"] != "strict_json_upgrade_required" || protocol.Details["rule"] != tc.rule {
					t.Fatalf("want typed strict refusal %s, got result=%+v error=%v", tc.rule, got, err)
				}
			case tc.message != "":
				requireInvalidGateIdentity(t, got, err, tc.message)
			default:
				if err != nil || got == nil || got.GateName != "verification" || !got.Passed {
					t.Fatalf("want accepted verification result, got result=%+v error=%v", got, err)
				}
			}
		})
	}
}

// The router must hand the caller the provider's structured refusal, not a
// flattened prose string: errors.As has to recover the *ProtocolError with its
// Code and Details (including next_action) intact. This is the regression guard
// for the same defect commit 14da0ac6 fixed in PluginProxyTool.Handle.
func TestProcessGateRouter_EvaluateGate_PreservesProtocolErrorCodeAndDetails(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
	}{
		{name: "semantic_code", code: "FORBIDDEN"},
		{name: "http_status_code_normalized", code: "HTTP_500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := NewPluginManager()
			transport := &recordingGateTransport{err: &ProtocolError{
				Code:    tc.code,
				Message: "provider refused the gate",
				Details: map[string]any{"next_action": "re-authenticate"},
			}}
			pm.plugins["provider"] = &ManagedPlugin{
				Discovered:  DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
				Transport:   transport,
				State:       StateActive,
				ActiveComps: map[string]bool{"review": true},
			}
			router := NewProcessGateRouter(NewComponentRouter(pm))

			_, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{
				GateName: "verification",
				Artifact: map[string]any{"task": "fixture"},
			})
			var pe *ProtocolError
			if !errors.As(err, &pe) {
				t.Fatalf("errors.As(*ProtocolError) = false; error %T = %v", err, err)
			}
			if pe.Code != tc.code {
				t.Errorf("Code = %q, want %q", pe.Code, tc.code)
			}
			if got := pe.Details["next_action"]; got != "re-authenticate" {
				t.Errorf("Details[next_action] = %v, want %q", got, "re-authenticate")
			}
		})
	}
}

func TestDecodeGateResultIdentity(t *testing.T) {
	for _, component := range []string{"gates", "review"} {
		t.Run(component, func(t *testing.T) {
			for _, tc := range []struct{ name, member, message string }{
				{"exact", `,"gate_name":"verification"`, ""},
				{"different", `,"gate_name":"llm_review"`, "provider result gate identity differs from request"},
				{"different_case", `,"gate_name":"Verification"`, "provider result gate identity differs from request"},
				{"empty", `,"gate_name":""`, "gate result requires gate_name"},
				{"omitted", "", "gate result requires gate_name"},
				{"null", `,"gate_name":null`, "gate result requires gate_name"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw := json.RawMessage(`{"passed":true,"violations":[]` + tc.member + `}`)
					got, err := DecodeGateResult("verification", component, raw)
					if tc.message != "" {
						requireInvalidGateIdentity(t, got, err, tc.message)
					} else if err != nil || got == nil || got.GateName != "verification" || !got.Passed {
						t.Fatalf("want accepted verification result, got result=%+v error=%v", got, err)
					}
				})
			}
		})
	}
}

func TestProcessGateRouter_RequiresBindingEcho(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["provider"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
		Transport:  &rawJSONTransport{raw: json.RawMessage(`{"passed":true,"gate_name":"llm_review"}`)},
		State:      StateActive, ActiveComps: map[string]bool{"review": true},
	}
	router := NewProcessGateRouter(NewComponentRouter(pm))
	got, err := router.EvaluateGate(t.Context(), &process.GateRouteRequest{GateName: "verification", ReviewType: "llm_review"})
	requireInvalidGateIdentity(t, got, err, "provider result gate identity differs from request")
}

func requireInvalidGateIdentity(t *testing.T, got *coreresult.Result, err error, message string) {
	t.Helper()
	var protocol *ProtocolError
	if got != nil || !errors.As(err, &protocol) || protocol.Code != "INVALID_RESULT" || protocol.Message != message {
		t.Fatalf("want INVALID_RESULT %q, got result=%+v error=%v", message, got, err)
	}
}

func TestGateResponseKeyDrift(t *testing.T) {
	type extendedResult struct {
		coreresult.Result
		Future string `json:"future_wire,omitempty"`
	}
	keys := gateResponseKeys(reflect.TypeFor[extendedResult]())
	if !slices.Contains(keys, "future_wire") {
		t.Error("a new DTO field is absent from its strict key set")
	}
	_, err := jsonstrict.Object([]byte(`{"FUTURE_WIRE":"value"}`), keys)
	var strict *jsonstrict.Error
	if !errors.As(err, &strict) || strict.Rule != "field_case" {
		t.Errorf("new DTO field's alias bypassed the original-byte classifier: %v", err)
	}
}
