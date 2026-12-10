package pluginruntime

import (
	"context"
	"encoding/json"
	"fmt"

	coreknowledge "wefthq.dev/weft/core/knowledge"
)

// ResourceProvider is the generic resource-component query surface used by
// plugin-owned tools and services that need knowledge/context lookups.
type ResourceProvider interface {
	HasProvider() bool
	Query(ctx context.Context, params json.RawMessage) (json.RawMessage, error)
	Get(ctx context.Context, id string) (json.RawMessage, error)
}

// KnowledgeSearchFromResourceProvider adapts a resource component to the
// service-layer knowledge search callback used by gate/tool composition.
//
// This returns the neutral core/knowledge.SearchResult so the host
// pluginruntime package no longer needs to round-trip through a plugin
// model package. Plugins that consume this function on the wire continue
// to unmarshal into their own DTOs at their adapter sites.
func KnowledgeSearchFromResourceProvider(rp ResourceProvider) coreknowledge.SearchFunc {
	if rp == nil || !rp.HasProvider() {
		return nil
	}
	return func(
		ctx context.Context,
		query string,
		subject string,
		limit int,
	) (*coreknowledge.SearchResult, error) {
		// The scope is forwarded opaquely under the neutral core/knowledge
		// "subject" key. The host composes no domain-specific key: the plugin
		// that owns the resources wire (e.g. the cloud plugin) maps "subject"
		// onto its own scope vocabulary, so no domain literal lives in core.
		params, err := json.Marshal(map[string]any{
			"action":  "search",
			"query":   query,
			"subject": subject,
			"limit":   limit,
		})
		if err != nil {
			return nil, fmt.Errorf("marshal knowledge search request: %w", err)
		}

		raw, err := rp.Query(ctx, params)
		if err != nil {
			return nil, err
		}

		var result coreknowledge.SearchResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, fmt.Errorf("decode knowledge search response: %w", err)
		}
		return &result, nil
	}
}
