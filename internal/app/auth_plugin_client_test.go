package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/plugin"
)

type appAuthClientMockTransport struct {
	responses map[string]json.RawMessage
	requests  []string
}

func (m *appAuthClientMockTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	m.requests = append(m.requests, req.Method)
	result, ok := m.responses[req.Method]
	if !ok {
		return &plugin.Response{
			Type:      plugin.TypeResponse,
			RequestID: req.RequestID,
			Error:     &plugin.ProtocolError{Code: "UNKNOWN_METHOD", Message: "unexpected auth method: " + req.Method},
		}, nil
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (m *appAuthClientMockTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (m *appAuthClientMockTransport) Close() error { return nil }

func TestInitializeAuthClient_WithPluginProviderUsesPluginOwnedState(t *testing.T) {
	sessionJSON, err := json.Marshal(auth.Session{
		IDToken:   "plugin-token",
		ExpiresAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		Email:     "plugin@example.com",
	})
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	transport := &appAuthClientMockTransport{
		responses: map[string]json.RawMessage{
			"refresh": sessionJSON,
		},
	}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("auth-plugin", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{Name: "auth-plugin"},
			Source:   plugin.SourceUser,
		},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"auth": true},
	})
	router := plugin.NewComponentRouter(pm)

	client, err := initializeAuthClient(router, nil, "https://api.example.com")
	if err != nil {
		t.Fatalf("initializeAuthClient: %v", err)
	}
	if client == nil {
		t.Fatal("initializeAuthClient returned nil client")
	}

	token, err := client.GetValidToken(context.Background())
	if err != nil {
		t.Fatalf("GetValidToken: %v", err)
	}
	if token != "plugin-token" {
		t.Fatalf("token = %q, want plugin-token", token)
	}
	if len(transport.requests) != 1 || transport.requests[0] != "refresh" {
		t.Fatalf("auth methods = %v, want [refresh]", transport.requests)
	}
}

func TestInitializeAuthClient_NoPluginProviderDoesNotCreateCoreAuthState(t *testing.T) {
	client, err := initializeAuthClient(nil, nil, "https://api.example.com")
	if err != nil {
		t.Fatalf("initializeAuthClient: %v", err)
	}
	if client != nil {
		t.Fatalf("initializeAuthClient returned %T, want nil without plugin auth owner", client)
	}
}
