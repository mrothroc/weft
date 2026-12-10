package pluginruntime

import (
	"sync"

	"wefthq.dev/weft/internal/mcp"
)

// ReviewStatusForwarderConfig carries host auth callbacks into a plugin-owned
// remote status forwarder factory.
type ReviewStatusForwarderConfig struct {
	APIURL   string
	TokenFn  mcp.TokenFunc
	TenantFn mcp.TenantFunc
}

type reviewStatusForwarderFactory func(ReviewStatusForwarderConfig) mcp.ReviewStatusForwarder

var reviewStatusForwarderFactories = struct {
	sync.RWMutex
	byPlugin map[string]reviewStatusForwarderFactory
}{
	byPlugin: map[string]reviewStatusForwarderFactory{},
}

// RegisterReviewStatusForwarderFactory registers a plugin-owned constructor
// for remote review-status fallback.
func RegisterReviewStatusForwarderFactory(pluginName string, factory func(ReviewStatusForwarderConfig) mcp.ReviewStatusForwarder) {
	if pluginName == "" || factory == nil {
		return
	}
	reviewStatusForwarderFactories.Lock()
	defer reviewStatusForwarderFactories.Unlock()
	reviewStatusForwarderFactories.byPlugin[pluginName] = factory
}

// ReviewStatusForwarderFor constructs the review-status fallback registered by
// pluginName, if any.
func ReviewStatusForwarderFor(pluginName string, cfg ReviewStatusForwarderConfig) mcp.ReviewStatusForwarder {
	reviewStatusForwarderFactories.RLock()
	factory := reviewStatusForwarderFactories.byPlugin[pluginName]
	reviewStatusForwarderFactories.RUnlock()
	if factory == nil {
		return nil
	}
	return factory(cfg)
}
