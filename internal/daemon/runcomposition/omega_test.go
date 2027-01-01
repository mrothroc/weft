package runcomposition

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// TestOmegaQuerier_UnscopedLegacyAnswerReturnsNoSignal proves an engine:model
// map from a provider that does not declare scoped omega is not a WEAK_ENGINE
// signal, even when it looks stable and high.
func TestOmegaQuerier_UnscopedLegacyAnswerReturnsNoSignal(t *testing.T) {
	const legacy = `{"claude:sonnet":{"omega":0.7,"pairs":[{"gate1":"a","gate2":"b","omega":0.7,"intersection_size":1,"union_size":2}],"gates":[],"sample_size":80,"stable":true,"model":"sonnet"}}`
	transport := plugin.NewEmbeddedTransport()
	var metricsCalls int
	if err := transport.RegisterHandler("daemon", daemonproto.MethodMetrics, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		metricsCalls++
		return json.RawMessage(legacy), nil
	}); err != nil {
		t.Fatal(err)
	}
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.LoadEmbeddedWithTransport(&plugin.Manifest{Name: "legacy", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}, transport)
	querier := omegaProvider(plugin.NewComponentRouter(pm))
	if querier == nil {
		t.Fatal("omegaProvider returned nil for a daemon provider")
	}
	q, ok := querier.(*pluginOmegaQuerier)
	if !ok {
		t.Fatalf("omegaProvider returned %T, want *pluginOmegaQuerier", querier)
	}
	omega, ok := q.GetOmega(t.Context(), worker.OmegaQuery{TaskID: "task", Engine: "claude", Model: "sonnet", GateName: "b"})
	if omega != 0 || ok {
		t.Fatalf("legacy omega = (%v, %t), want no signal", omega, ok)
	}
	if metricsCalls != 0 {
		t.Fatalf("unscoped provider queried metrics %d times, want 0", metricsCalls)
	}
}

type scopedOmegaRouter struct {
	params daemonproto.MetricsParams
	scope  string
	result string
	reads  int
	err    error
}

func (r *scopedOmegaRouter) RouteDaemon(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Method == "task_get" {
		return &plugin.Response{Result: json.RawMessage(fmt.Sprintf(`{"found":true,"task":{"id":"task","container_id":%q}}`, r.scope))}, nil
	}
	r.reads++
	if err := json.Unmarshal(req.Params, &r.params); err != nil {
		return nil, err
	}
	return &plugin.Response{Result: json.RawMessage(r.result)}, r.err
}

func TestScopedOmega_ExactOrNoSignal(t *testing.T) {
	r := &scopedOmegaRouter{scope: "A", result: `{"e":{"project_id":"A","model":"m:1","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`}
	q := &pluginOmegaQuerier{router: r, scoped: true}
	in := worker.OmegaQuery{TaskID: "task", Engine: "e", Model: "m:1", GateName: "g"}
	check := func(score float64, stable bool, reads int) {
		t.Helper()
		got, ok := q.GetOmega(t.Context(), in)
		if got != score || ok != stable || r.reads != reads {
			t.Fatalf("omega=%v stable=%t metrics calls=%d", got, ok, r.reads)
		}
	}
	check(1, true, 1)
	r.scope = "B"
	check(0, false, 2)
	r.scope = ""
	check(0, false, 2)
	r.scope = "A"
	in.Model = "m:2"
	check(0, false, 3)
	in.Model = "m:1"
	in.GateName = "other"
	check(0, false, 4)
	in.GateName = "g"
	r.result = `{"e":{"omega":1,"stable":true}}`
	check(0, false, 5)
	r.err = fmt.Errorf("metrics: %w", &plugin.DaemonBindingsChangedError{Surface: "worker omega"})
	check(0, false, 6)
	r.err = nil
	check(0, false, 6)
}

func TestScopedOmega_MissingOrMismatchedEchoReturnsNoSignal(t *testing.T) {
	const matching = `{"e":{"project_id":"A","model":"m:1","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`
	for _, tc := range []struct {
		name   string
		result string
	}{
		{"missing-project", `{"e":{"model":"m:1","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
		{"missing-model", `{"e":{"project_id":"A","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
		{"missing-gate", `{"e":{"project_id":"A","model":"m:1","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
		{"mismatched-project", `{"e":{"project_id":"B","model":"m:1","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
		{"mismatched-model", `{"e":{"project_id":"A","model":"m:2","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
		{"mismatched-gate", `{"e":{"project_id":"A","model":"m:1","gate_name":"other","omega":1,"stable":true,"sample_size":5,"pairs":10}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &scopedOmegaRouter{scope: "A", result: tc.result}
			q := &pluginOmegaQuerier{router: r, scoped: true}
			in := worker.OmegaQuery{TaskID: "task", Engine: "e", Model: "m:1", GateName: "g"}
			if omega, ok := q.GetOmega(t.Context(), in); omega != 0 || ok {
				t.Fatalf("omega = (%v, %t), want no signal for %s", omega, ok, tc.name)
			}
			if r.reads != 1 {
				t.Fatalf("metrics reads = %d, want 1", r.reads)
			}
		})
	}
	t.Run("matching-control", func(t *testing.T) {
		r := &scopedOmegaRouter{scope: "A", result: matching}
		q := &pluginOmegaQuerier{router: r, scoped: true}
		in := worker.OmegaQuery{TaskID: "task", Engine: "e", Model: "m:1", GateName: "g"}
		if omega, ok := q.GetOmega(t.Context(), in); omega != 1 || !ok {
			t.Fatalf("matching omega = (%v, %t), want (1, true)", omega, ok)
		}
	})
}

func TestScopedOmega_EffortEchoRequired(t *testing.T) {
	for _, model := range []string{"m", ""} {
		for _, echo := range []string{"high", "medium", ""} {
			score := daemonproto.OmegaScore{ProjectID: "A", Model: model, Effort: echo, Omega: 1, Stable: true, SampleSize: 5, Pairs: 10}
			if model != "" {
				score.GateName = "g"
			}
			raw, _ := json.Marshal(map[string]daemonproto.OmegaScore{"e": score})
			r := &scopedOmegaRouter{scope: "A", result: string(raw)}
			q := &pluginOmegaQuerier{router: r, scoped: true}
			v, ok := q.GetOmega(t.Context(), worker.OmegaQuery{TaskID: "task", Engine: "e", Model: model, GateName: "g", Effort: "high"})
			if r.reads != 1 || r.params.Effort != "high" || ok != (echo == "high") || ok && v != 1 || !ok && v != 0 {
				t.Fatalf("model=%q echo=%q result=(%v,%v) router=%+v", model, echo, v, ok, r)
			}
		}
	}
}
