package plugin

import (
	"log/slog"
)

// PluginUnhealthyHook is the seam for the heartbeat monitor.
// When the heartbeat detects a missed ping, it calls OnPluginUnhealthy.
// The implementation decides whether to restart (idle) or fail (active command).
type PluginUnhealthyHook interface {
	OnPluginUnhealthy(pluginName string)
}

// ActiveRequestCounter exposes the number of in-flight requests on a transport.
// StdioTransport implements this interface (via the activeRequests atomic).
type ActiveRequestCounter interface {
	ActiveRequests() int32
}

// IdleRestartPolicy implements PluginUnhealthyHook with idle-only restart semantics.
// - If activeRequests == 0 (idle): triggers a single restart attempt
// - If activeRequests > 0 (active): marks the plugin as failed without restart
// Manifests MAY override to fail-fast (stricter) but never looser.
type IdleRestartPolicy struct {
	transport  *RecoverableTransport
	logger     *slog.Logger
	pluginName string
}

// NewIdleRestartPolicy creates an IdleRestartPolicy for the given transport.
func NewIdleRestartPolicy(rt *RecoverableTransport, pluginName string, logger *slog.Logger) *IdleRestartPolicy {
	if logger == nil {
		logger = slog.Default()
	}
	return &IdleRestartPolicy{
		transport:  rt,
		logger:     logger,
		pluginName: pluginName,
	}
}

// OnPluginUnhealthy implements PluginUnhealthyHook.
// Called by the heartbeat monitor when a ping times out.
func (p *IdleRestartPolicy) OnPluginUnhealthy(pluginName string) {
	if p.transport == nil {
		return
	}
	active := p.transport.ActiveRequests()
	if active > 0 {
		p.logger.Error("plugin unhealthy during active command - failing plugin without restart",
			"plugin", pluginName,
			"active_requests", active,
		)
		p.transport.markFailed()
		return
	}
	p.logger.Warn("plugin unhealthy while idle - attempting restart",
		"plugin", pluginName,
	)
	if err := p.transport.restartIdle(); err != nil {
		p.logger.Error("idle restart failed - plugin marked failed",
			"plugin", pluginName,
			"error", err,
		)
	}
}
