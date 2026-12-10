package plugin

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/process"
)

func TestHTTPDeadEvaluation(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	_ = l.Close()
	tr := NewHTTPTransport("http://" + addr)
	_, e = tr.Send(context.Background(), &Request{Component: "review", Method: "evaluate"})
	if got := gate.ClassifyEvaluationError(context.Background(), e); got != "transport_failure" {
		t.Fatalf("reason=%q error=%v", got, e)
	}
}

func TestHTTPUnavailableModes(t *testing.T) {
	for _, row := range []struct {
		status int
		reason string
	}{{500, "provider_error"}, {502, "plugin_disconnected"}, {504, "evaluation_deadline"}, {408, "evaluation_deadline"}, {429, "provider_busy"}, {503, "provider_error"}, {599, "provider_error"}, {400, ""}, {401, ""}, {403, ""}, {404, ""}, {409, ""}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(row.status) }))
		_, err := NewHTTPTransport(srv.URL).Send(context.Background(), &Request{Component: "review", Method: "evaluate"})
		srv.Close()
		if got := gate.ClassifyEvaluationError(context.Background(), NormalizeGateEvaluationError(err)); got != row.reason {
			t.Errorf("%d: %q %v", row.status, got, err)
		}
	}
	t.Run("non_answering_listener", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		defer srv.Close()
		parent := context.Background()
		ctx, cancel := context.WithTimeout(parent, 30*time.Millisecond)
		defer cancel()
		_, err := NewHTTPTransport(srv.URL).Send(ctx, &Request{Component: "review", Method: "evaluate"})
		if got := gate.ClassifyEvaluationError(parent, err); got != "evaluation_deadline" {
			t.Fatalf("%q %v", got, err)
		}
		t.Logf("reason=%s error=%v", gate.ClassifyEvaluationError(parent, err), err)
	})
	t.Run("truncated_body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		}))
		defer srv.Close()
		_, err := NewHTTPTransport(srv.URL).Send(context.Background(), &Request{Component: "review", Method: "evaluate"})
		if got := gate.ClassifyEvaluationError(context.Background(), err); got != "transport_failure" {
			t.Fatalf("%q %v", got, err)
		}
	})
}

func TestGateStartupClassification(t *testing.T) {
	for _, row := range []struct {
		err  error
		want string
	}{{ErrPluginEOF, "plugin_disconnected"}, {ErrStartupTimeout, "startup_failure"}, {ErrHandshakeTimeout, "startup_failure"}, {ErrVersionMismatch, ""}} {
		if got := gate.ClassifyEvaluationError(context.Background(), NormalizeGateEvaluationError(row.err)); got != row.want {
			t.Errorf("%v: %q", row.err, got)
		}
	}
}

func TestRoutedInvalidResultCannotBeWaived(t *testing.T) {
	for _, body := range []string{"{}", "null", `{"passed":null}`, `{"passed":"true"}`} {
		var reachedProvider atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reachedProvider.Store(true)
			_, _ = fmt.Fprint(w, body)
		}))
		pm := NewPluginManager()
		review := &Component{
			Enabled:          true,
			HandlesGateTypes: []string{"check"},
			Config:           map[string]any{"review_kind_by_type": map[string][]string{"check": {"fixture-kind"}}},
		}
		err := pm.Load([]DiscoveredPlugin{{Source: SourceProject, Manifest: &Manifest{
			Name: "fixture", Version: "1.0.0", Transport: "http", Endpoint: srv.URL,
			Components: NewComponentMap(map[string]*Component{"review": review}),
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
			t.Fatal(err)
		}
		result, err := NewProcessGateRouter(NewComponentRouter(pm)).EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "check"})
		_ = pm.Close()
		srv.Close()
		if !reachedProvider.Load() || err == nil || result != nil || gate.ClassifyEvaluationError(context.Background(), err) != "" {
			t.Errorf("body=%s reachedProvider=%t result=%+v err=%v", body, reachedProvider.Load(), result, err)
		}
	}
}
