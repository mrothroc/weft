package pluginserver

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestMakeOrderPreservesFirstOccurrenceOfDuplicateKeys(t *testing.T) {
	first := orderingKey{domain: "task", first: "a"}
	second := orderingKey{domain: "task", first: "b"}
	third := orderingKey{domain: "task", first: "c"}
	fields := parseOrderFields(json.RawMessage(`{}`))
	got := makeOrder(fields, first, second, first, third, second)
	if want := []orderingKey{first, second, third}; got.global || !slices.Equal(got.keys, want) {
		t.Fatalf("order = %+v, want %v", got, want)
	}
}

func TestServerOrderingKeyExtraction(t *testing.T) {
	worker := orderingKey{domain: "worker", first: "execution"}
	acquisition := orderingKey{domain: "scheduler", first: "provider", second: "acquisition"}
	dispatch := orderingKey{domain: "dispatch", first: "authority", second: "scope", third: "admission"}
	preparation := orderingKey{domain: "preparation", first: "preparation"}
	task := orderingKey{domain: "task", first: "task"}
	binding := `{"authority_id":"authority","scope":"scope","admission_key":"admission","preparation_id":"preparation"}`
	source := `{"provider_namespace":"provider","acquisition_id":"acquisition"}`

	tests := []struct {
		name, component, method, params string
		keys                            []orderingKey
		global                          bool
	}{
		{"record", "daemon", "worker_process_record", `{"binding":{"execution_id":"execution"}}`, []orderingKey{worker}, false},
		{"renew", "daemon", "worker_renew", `{"execution_id":"execution"}`, []orderingKey{worker}, false},
		{"workspace recovery hold", "daemon", "worker_hold_workspace_recovery", `{"execution_id":"execution"}`, []orderingKey{worker}, false},
		{"lease loss", "daemon", "worker_lease_lost", `{"loss":{"execution_id":"execution"}}`, []orderingKey{worker}, false},
		{"bad key type", "daemon", "worker_renew", `{"execution_id":12}`, nil, true},
		{"duplicate key field", "daemon", "worker_renew", `{"execution_id":"one","execution_id":"two"}`, nil, true},
		{"legacy lease", "daemon", "scheduler_lease", `{"version":1}`, nil, true},
		{"extend", "daemon", "scheduler_extend", `{"acquisition":` + source + `}`, []orderingKey{acquisition}, false},
		{"transfer", "daemon", "scheduler_dispatch_transfer", `{"source":` + source + `,"target":{"binding":` + binding + `}}`, []orderingKey{dispatch, preparation, acquisition}, false},
		{"cancel selection", "daemon", "scheduler_dispatch_cancel", `{"source":` + source + `}`, []orderingKey{acquisition}, false},
		{"cancel candidate", "daemon", "scheduler_dispatch_cancel", `{"target":{"binding":` + binding + `}}`, []orderingKey{dispatch, preparation}, false},
		{"task alias", "tasks", "update", `{"id":"task"}`, []orderingKey{task}, false},
		{"conflicting task aliases", "tasks", "update", `{"id":"one","task_id":"two"}`, nil, true},
		{"generic task storage", "storage", "update", `{"entity":"tasks","id":"task"}`, []orderingKey{task}, false},
		{"landing settlement", "storage", daemonproto.MethodLandSettle, `{"scope":{"project":"/project"}}`, []orderingKey{{domain: "landing", first: "/project"}}, false},
		{"retired gates settlement", "gates", daemonproto.MethodLandSettle, `{}`, nil, false},
		{"validate binding", "gates", "validate_binding", `{}`, nil, false},
		{"unknown gate name", "gates", "evaluate", `{"name":4}`, nil, false},
		{"unknown method", "daemon", "future_verb", `{}`, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry()
			registry.Register(tt.component, tt.method, func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil })
			server := NewServer("test", "test", nil, registry)
			req := transport.Request{Component: tt.component, Method: tt.method, Params: json.RawMessage(tt.params)}
			got := server.requestOrder(req)
			if got.global != tt.global || !slices.Equal(got.keys, tt.keys) {
				t.Fatalf("ordering = %+v, want GLOBAL=%t, %v", got, tt.global, tt.keys)
			}
		})
	}

	server := NewServer("test", "test", nil, NewRegistry())
	if order := server.requestOrder(transport.Request{Component: "gates", Method: "evaluate"}); !order.global {
		t.Fatal("unregistered gate evaluation must fall back to GLOBAL")
	}
}

func TestServerOrderingClassificationIncludesInactiveProfiles(t *testing.T) {
	registry := NewRegistry()
	registerMaintenanceHandlers(registry, nil)
	registry.registerInactiveDecisionHandlers(nil, nil)
	registerWorkspaceRecoveryInspection(registry, "", "")
	if err := ValidateOrdering(registry); err != nil {
		t.Fatal(err)
	}
}
