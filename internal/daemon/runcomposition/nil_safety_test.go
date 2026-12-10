package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type reviewResponseRouter struct{}

func (reviewResponseRouter) RouteDaemon(context.Context, *plugin.Request) (*plugin.Response, error) {
	return &plugin.Response{Result: json.RawMessage(`{"fixture":true}`)}, nil
}
func TestRouteAbsentDaemonTypedRefusal(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("missing router panicked: %v", p)
		}
	}()
	var refusal *plugin.ProtocolError
	err := route(nil, "fixture", struct{}{}, new(any))
	if !errors.As(err, &refusal) || refusal.Details["missing_capability"] != "daemon" {
		t.Fatalf("missing typed daemon refusal: %v", err)
	}
}
func TestRouteNilOutputDiscardsResult(t *testing.T) {
	if err := route(reviewResponseRouter{}, "fixture", struct{}{}, nil); err != nil {
		t.Fatalf("nil output should discard successful result: %v", err)
	}
}
func TestPromptBackendAbsentFailsOpen(t *testing.T) {
	for _, b := range []*pluginPromptContextBackend{nil, {}, {router: (*plugin.ComponentRouter)(nil)}} {
		t.Run("absent", func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("absent prompt backend panicked: %v", p)
				}
			}()

			caps, validate, err := b.ObservePromptCapabilities(t.Context(), []string{"policy"})
			if len(caps) != 0 || validate != nil || err != nil {
				t.Fatalf("absent backend granted capabilities: %v %v", caps, err)
			}
			spec := []byte(`{"fixture":true}`)
			if got := b.Extract(spec); !reflect.DeepEqual(got, worker.PromptFields{}) {
				t.Fatalf("fields=%+v", got)
			}
			if got := b.Augment(spec, "task", "title", "description"); string(got) != string(spec) {
				t.Fatalf("spec changed: %s", got)
			}
		})
	}
}

func TestConfigurePoolNilLoop(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("nil pool configuration panicked: %v", p)
		}
	}()
	Capabilities{}.ConfigurePool(nil)
}
func TestEngineFactoryNilRegistryRefuses(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("nil registry panicked: %v", p)
		}
	}()
	engine, err := EngineFactoryFromRegistry(nil)("fixture")
	if engine != nil || err == nil {
		t.Fatalf("nil registry admitted an engine: %v %v", engine, err)
	}
}
