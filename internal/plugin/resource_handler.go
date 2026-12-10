package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ResourceQueryRequest is the expected JSON structure for resource query params.
type ResourceQueryRequest struct {
	Query        string `json:"query"`
	ResourceType string `json:"resource_type,omitempty"`
}

// ResourceGetRequest is the expected JSON structure for resource get params.
type ResourceGetRequest struct {
	ID string `json:"id"`
}

// ResourceRouterAdapter adapts a ComponentRouter to a resource provider interface,
// allowing the knowledge MCP tool to transparently route queries through a plugin
// when the resources component is active. When no resource provider is available,
// the knowledge tool falls back to its direct BFF client.
type ResourceRouterAdapter struct {
	Router *ComponentRouter
}

// HasProvider reports whether any active plugin provides the resources component.
func (a *ResourceRouterAdapter) HasProvider() bool {
	return a.Router.HasResourceProvider()
}

// resourceTimeout is the maximum time to wait for a plugin resource response.
// This prevents indefinite hangs when the plugin is unresponsive.
const resourceTimeout = 45 * time.Second

// Query sends a resource query request through the plugin's resources component.
// The raw JSON response from the plugin is returned for the caller to unmarshal.
func (a *ResourceRouterAdapter) Query(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, resourceTimeout)
	defer cancel()

	resp, err := a.Router.RouteResource(ctx, &Request{
		Type:      TypeRequest,
		Method:    "query",
		Params:    params,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		return nil, fmt.Errorf("route resource query: %w", err)
	}
	return resp.Result, nil
}

// Get sends a resource get request through the plugin's resources component.
// The raw JSON response from the plugin is returned for the caller to unmarshal.
func (a *ResourceRouterAdapter) Get(ctx context.Context, id string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, resourceTimeout)
	defer cancel()

	params, err := json.Marshal(ResourceGetRequest{ID: id})
	if err != nil {
		return nil, fmt.Errorf("marshal resource get request: %w", err)
	}

	resp, err := a.Router.RouteResource(ctx, &Request{
		Type:      TypeRequest,
		Method:    "get",
		Params:    params,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		return nil, fmt.Errorf("route resource get: %w", err)
	}
	return resp.Result, nil
}
