package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	internalmcp "wefthq.dev/weft/internal/mcp"
	internalplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

const v84Owner = "neutral-review-fixture"

type v84Fixture struct {
	runtime   *v84ReviewRuntime
	transport *internalplugin.EmbeddedTransport
	router    *internalplugin.ProcessGateRouter
	forwarder *v84StatusForwarder
}

type v84ReviewRuntime struct{}

type v84StatusForwarder struct {
	calls atomic.Int32
}

func newV84Fixture(tb testing.TB) *v84Fixture {
	tb.Helper()

	fixture := &v84Fixture{
		runtime:   &v84ReviewRuntime{},
		transport: internalplugin.NewEmbeddedTransport(),
		forwarder: &v84StatusForwarder{},
	}
	if err := fixture.transport.RegisterHandler("review", "evaluate", fixture.handleReviewEvaluate); err != nil {
		tb.Fatalf("RegisterHandler(review/evaluate): %v", err)
	}

	manager := internalplugin.NewPluginManager()
	manager.LoadDiscoveredWithTransport(internalplugin.DiscoveredPlugin{
		Manifest: &internalplugin.Manifest{
			Name:        v84Owner,
			Version:     "v8.4.0-test",
			Description: "Neutral v8.4 review-flow fixture",
			Components: internalplugin.NewComponentMap(map[string]*internalplugin.Component{
				"review": &internalplugin.Component{
					Enabled:          true,
					HandlesGateTypes: []string{"neutral-review"},
					Config: map[string]any{"review_kind_by_type": map[string][]string{
						"neutral":        {"fixture-scope"},
						"neutral-review": {"fixture-scope"},
					}},
				},
			}),
		},
		Source: internalplugin.SourceEmbedded,
	}, fixture.transport)
	fixture.router = internalplugin.NewProcessGateRouter(internalplugin.NewComponentRouter(manager))

	pluginruntime.RegisterGateResultDecoder(v84Owner, fixture.runtime)
	pluginruntime.RegisterReviewStatusForwarderFactory(v84Owner, func(pluginruntime.ReviewStatusForwarderConfig) internalmcp.ReviewStatusForwarder {
		return fixture.forwarder
	})

	return fixture
}

func (f *v84Fixture) handleReviewEvaluate(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(params, &envelope); err != nil {
		return nil, fmt.Errorf("decode route envelope: %w", err)
	}
	if string(envelope["review_kind"]) != `"fixture-scope"` {
		return nil, fmt.Errorf("provider scope missing from route envelope: %s", params)
	}
	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(envelope["project_data"], &evidence); err != nil || string(evidence["file_count"]) != "1" {
		return nil, fmt.Errorf("provider evidence missing from route payload: %s", params)
	}
	for _, forbidden := range []string{"input", "provider_payload", "file_count", "submitted_files", "file_content"} {
		if _, ok := envelope[forbidden]; ok {
			return nil, fmt.Errorf("host/provider boundary leaked %q in route envelope: %s", forbidden, params)
		}
	}
	return json.Marshal(v84CoreResult("neutral-review"))
}

func (v84ReviewRuntime) GateResultFromCoreResult(name string, cr *coreresult.Result) (coregate.GateResult, string, error) {
	return pluginruntime.GateResultFromNeutralResult(name, cr)
}

func (f *v84StatusForwarder) FetchPersisted(_ context.Context, sessionID string) (*internalmcp.PersistedReviewStatus, error) {
	f.calls.Add(1)
	count := int64(1)
	return &internalmcp.PersistedReviewStatus{
		State:         "complete",
		Terminal:      true,
		Verdict:       "accepted",
		FindingsCount: &count,
	}, nil
}

func TestV84NeutralReviewFlowHostSeesOnlyNeutralEnvelopes(t *testing.T) {
	fixture := newV84Fixture(t)
	decoder := pluginruntime.GateResultDecoderFor(v84Owner)
	if decoder == nil {
		t.Fatal("fixture decoder was not registered")
	}

	localResult := v84CoreResult("local-neutral-review")
	assertCoreResultEnvelopeFields(t, "local runtime result", localResult)
	if gateResult, disposition, err := decoder.GateResultFromCoreResult("neutral-review", localResult); err != nil {
		t.Fatalf("GateResultFromCoreResult: %v", err)
	} else if !gateResult.Passed || disposition != "approved" {
		t.Fatalf("decoded gate result = %+v disposition=%q, want passed approved", gateResult, disposition)
	}

	routeArtifact := map[string]any{"root": "/workspace", "file_count": 1}
	routedResult, err := fixture.router.EvaluateGate(
		internalplugin.WithReviewFocus(context.Background(), "correctness"),
		&process.GateRouteRequest{
			GateName:   "neutral-review",
			ReviewType: "neutral",
			Root:       "/workspace",
			Artifact:   routeArtifact,
		},
	)
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	assertCoreResultEnvelopeFields(t, "routed review result", routedResult)

	forwarder := pluginruntime.ReviewStatusForwarderFor(v84Owner, pluginruntime.ReviewStatusForwarderConfig{})
	statusRaw := callV84ReviewStatus(t, forwarder, "session-123")
	assertJSONFieldSet(t, "review status", statusRaw, []string{
		"cursor",
		"done",
		"findings_count",
		"messages",
		"review_source",
		"session_id",
		"started_at",
		"verdict",
	})
	if fixture.forwarder.calls.Load() != 1 {
		t.Fatalf("status forwarder calls = %d, want 1", fixture.forwarder.calls.Load())
	}

	assertNoWeftLocalDTOLeak(t, localResult, routedResult, routeArtifact, forwarder, decoder)
}

func v84CoreResult(gateName string) *coreresult.Result {
	return &coreresult.Result{
		Passed:   true,
		GateName: gateName,
		Reason:   "fixture accepted neutral envelope",
		Details:  json.RawMessage(`{"provider_private":"retained"}`),
	}
}

func assertCoreResultEnvelopeFields(tb testing.TB, label string, result *coreresult.Result) {
	tb.Helper()
	if result == nil {
		tb.Fatalf("%s: nil result", label)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		tb.Fatalf("%s: marshal result: %v", label, err)
	}
	assertJSONFieldSet(tb, label, raw, []string{"details", "gate_name", "passed", "reason"})
	if strings.Contains(string(raw), "provider_payload") {
		tb.Fatalf("%s: provider route payload leaked into host-visible result: %s", label, raw)
	}
}

func assertJSONFieldSet(tb testing.TB, label string, raw []byte, want []string) {
	tb.Helper()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		tb.Fatalf("%s: decode JSON %s: %v", label, raw, err)
	}
	gotKeys := make([]string, 0, len(got))
	for key := range got {
		gotKeys = append(gotKeys, key)
	}
	sort.Strings(gotKeys)
	wantKeys := append([]string(nil), want...)
	sort.Strings(wantKeys)
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		tb.Fatalf("%s fields = %v, want exactly %v; body=%s", label, gotKeys, wantKeys, raw)
	}
	for _, forbidden := range []string{"project_data", "submitted_files", "file_content", "provider_progress"} {
		if _, ok := got[forbidden]; ok {
			tb.Fatalf("%s exposed provider field %q in host envelope: %s", label, forbidden, raw)
		}
	}
}

func callV84ReviewStatus(tb testing.TB, forwarder internalmcp.ReviewStatusForwarder, sessionID string) []byte {
	tb.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"session_id": sessionID}
	result, err := internalmcp.HandleReviewStatus(context.Background(), internalmcp.NewReviewTracker(4, time.Minute), forwarder, req)
	if err != nil {
		tb.Fatalf("HandleReviewStatus: %v", err)
	}
	if result.IsError {
		tb.Fatalf("HandleReviewStatus returned tool error: %+v", result.Content)
	}
	for _, content := range result.Content {
		if text, ok := content.(gomcp.TextContent); ok {
			return []byte(text.Text)
		}
	}
	tb.Fatalf("HandleReviewStatus returned no text content: %#v", result.Content)
	return nil
}

func assertNoWeftLocalDTOLeak(tb testing.TB, values ...any) {
	tb.Helper()
	seen := map[reflect.Type]bool{}
	for _, value := range values {
		assertTypeNotFromWeftLocal(tb, reflect.TypeOf(value), seen)
	}
}

func assertTypeNotFromWeftLocal(tb testing.TB, typ reflect.Type, seen map[reflect.Type]bool) {
	tb.Helper()
	if typ == nil || seen[typ] {
		return
	}
	seen[typ] = true
	if strings.Contains(typ.PkgPath(), "/plugins/weft-local/") {
		tb.Fatalf("plugin-owned DTO leaked across host boundary: %s.%s", typ.PkgPath(), typ.Name())
	}
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
		assertTypeNotFromWeftLocal(tb, typ.Elem(), seen)
	case reflect.Map:
		assertTypeNotFromWeftLocal(tb, typ.Key(), seen)
		assertTypeNotFromWeftLocal(tb, typ.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			assertTypeNotFromWeftLocal(tb, typ.Field(i).Type, seen)
		}
	case reflect.Interface:
		if typ.NumMethod() == 0 {
			return
		}
		for i := 0; i < typ.NumMethod(); i++ {
			method := typ.Method(i)
			assertTypeNotFromWeftLocal(tb, method.Type, seen)
		}
	case reflect.Func:
		for i := 0; i < typ.NumIn(); i++ {
			assertTypeNotFromWeftLocal(tb, typ.In(i), seen)
		}
		for i := 0; i < typ.NumOut(); i++ {
			assertTypeNotFromWeftLocal(tb, typ.Out(i), seen)
		}
	}
}
