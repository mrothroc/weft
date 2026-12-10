package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	coretransport "wefthq.dev/weft/core/plugin/transport"
)

const (
	defaultHeartbeatMaxMisses = 3
	defaultHeartbeatGaugeSize = 10
	minHeartbeatInterval      = 100 * time.Millisecond
	maxHeartbeatInterval      = 60 * time.Second
)

type pluginSender interface {
	Send(ctx context.Context, req *Request) (*Response, error)
}

type HeartbeatConfig struct {
	Interval  time.Duration // default: transport.DefaultPingInterval (10s)
	Timeout   time.Duration // default: transport.DefaultPingTimeout (5s)
	MaxMisses int           // default 3, minimum 1
	GaugeSize int           // number of latency samples to retain (min 10, default 10)
	Logger    *slog.Logger
}

func DefaultHeartbeatConfig() HeartbeatConfig {
	return HeartbeatConfig{
		Interval:  coretransport.DefaultPingInterval,
		Timeout:   coretransport.DefaultPingTimeout,
		MaxMisses: defaultHeartbeatMaxMisses,
		GaugeSize: defaultHeartbeatGaugeSize,
		Logger:    slog.Default(),
	}
}

type HeartbeatDispatcher struct {
	sender     pluginSender
	pluginName string
	cfg        HeartbeatConfig
	hook       PluginUnhealthyHook

	latencySamples []time.Duration
	latencyHead    int
	latencyCount   int

	consecutiveMisses  int
	pingRejectedWarned bool

	mu        sync.Mutex
	stopCh    chan struct{}
	doneCh    chan struct{}
	startOnce sync.Once
	stopOnce  sync.Once
}

func NewHeartbeatDispatcher(sender pluginSender, pluginName string, hook PluginUnhealthyHook, cfg HeartbeatConfig) *HeartbeatDispatcher {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Interval == 0 {
		cfg.Interval = coretransport.DefaultPingInterval
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = coretransport.DefaultPingTimeout
	}
	if cfg.MaxMisses == 0 {
		cfg.MaxMisses = defaultHeartbeatMaxMisses
	}
	if cfg.MaxMisses < 1 {
		cfg.MaxMisses = 1
	}
	if cfg.GaugeSize < defaultHeartbeatGaugeSize {
		cfg.GaugeSize = defaultHeartbeatGaugeSize
	}

	if raw, ok := os.LookupEnv("WEFT_HEARTBEAT_INTERVAL"); ok {
		cfg.Interval = parseHeartbeatInterval(raw, cfg.Interval, cfg.Logger)
	}
	if raw, ok := os.LookupEnv("WEFT_HEARTBEAT_MAX_MISSES"); ok {
		cfg.MaxMisses = parseHeartbeatMaxMisses(raw, cfg.MaxMisses, cfg.Logger)
	}

	return &HeartbeatDispatcher{
		sender:         sender,
		pluginName:     pluginName,
		cfg:            cfg,
		hook:           hook,
		latencySamples: make([]time.Duration, cfg.GaugeSize),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}
}

func (hd *HeartbeatDispatcher) Start() {
	hd.startOnce.Do(func() {
		go hd.runLoop()
	})
}

func (hd *HeartbeatDispatcher) Stop() {
	hd.startOnce.Do(func() {
		go hd.runLoop()
	})
	hd.stopOnce.Do(func() {
		close(hd.stopCh)
	})
	<-hd.doneCh
}

func (hd *HeartbeatDispatcher) runLoop() {
	defer close(hd.doneCh)
	ticker := time.NewTicker(hd.cfg.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-hd.stopCh:
			return
		case <-ticker.C:
			hd.doPing()
		}
	}
}

// pingErrorProvesLife reports whether a failed ping still proves the plugin
// is alive: a well-formed protocol error RESPONSE arrived over the wire
// (e.g. a plugin without a plugin.ping handler replies COMPONENT_NOT_AVAILABLE).
// Host-synthesized ProtocolErrors (PLUGIN_CRASHED, TIMEOUT) and transport/context
// errors carry no evidence of life and stay misses.
func pingErrorProvesLife(err error) bool {
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		return false
	}
	return pe.Code != "PLUGIN_CRASHED" && pe.Code != "TIMEOUT"
}

func (hd *HeartbeatDispatcher) doPing() {
	if counter, ok := hd.sender.(ActiveRequestCounter); ok {
		active := counter.ActiveRequests()
		if active > 0 {
			hd.cfg.Logger.Debug("skipping heartbeat ping while requests are in flight",
				"plugin", hd.pluginName,
				"active_requests", active,
			)
			return
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), hd.cfg.Timeout)
	defer cancel()

	req := &Request{
		Type:      TypeRequest,
		Component: "plugin",
		Method:    coretransport.MethodPing,
		Params:    json.RawMessage("{}"),
		RequestID: uuid.NewString(),
	}

	start := time.Now()
	_, err := hd.sender.Send(ctx, req)
	latency := time.Since(start)

	pingRejected := err != nil && pingErrorProvesLife(err)
	logPingRejectedWarn := false

	hd.mu.Lock()
	hd.latencySamples[hd.latencyHead] = latency
	hd.latencyHead = (hd.latencyHead + 1) % hd.cfg.GaugeSize
	if hd.latencyCount < hd.cfg.GaugeSize {
		hd.latencyCount++
	}

	if err == nil || pingRejected {
		hd.consecutiveMisses = 0
		if pingRejected {
			logPingRejectedWarn = !hd.pingRejectedWarned
			hd.pingRejectedWarned = true
		}
		hd.mu.Unlock()

		if err == nil {
			hd.cfg.Logger.Debug("plugin heartbeat ok",
				"plugin", hd.pluginName,
				"latency_ms", latency.Milliseconds(),
				"missed", false,
				"consecutive_miss_count", 0,
			)
		} else if logPingRejectedWarn {
			hd.cfg.Logger.Warn("plugin heartbeat ping rejected but plugin is alive",
				"plugin", hd.pluginName,
				"error", err,
			)
		} else {
			hd.cfg.Logger.Debug("plugin heartbeat ping rejected but plugin is alive",
				"plugin", hd.pluginName,
				"error", err,
			)
		}
		return
	}

	hd.consecutiveMisses++
	misses := hd.consecutiveMisses
	if misses >= hd.cfg.MaxMisses {
		hd.consecutiveMisses = 0
	}
	hd.mu.Unlock()

	hd.cfg.Logger.Warn("plugin heartbeat missed",
		"plugin", hd.pluginName,
		"latency_ms", latency.Milliseconds(),
		"missed", true,
		"consecutive_miss_count", misses,
		"error", err,
	)
	if misses >= hd.cfg.MaxMisses {
		hd.cfg.Logger.Error("plugin unhealthy: consecutive missed heartbeats exceeded threshold",
			"plugin", hd.pluginName,
			"max_misses", hd.cfg.MaxMisses,
		)
		if hd.hook != nil {
			hd.hook.OnPluginUnhealthy(hd.pluginName)
		}
	}
}

func (hd *HeartbeatDispatcher) LatencySamples() []time.Duration {
	hd.mu.Lock()
	defer hd.mu.Unlock()
	if hd.latencyCount == 0 {
		return nil
	}
	out := make([]time.Duration, hd.latencyCount)
	for i := 0; i < hd.latencyCount; i++ {
		idx := (hd.latencyHead - hd.latencyCount + i + hd.cfg.GaugeSize) % hd.cfg.GaugeSize
		out[i] = hd.latencySamples[idx]
	}
	return out
}

func parseHeartbeatInterval(raw string, defaultVal time.Duration, logger *slog.Logger) time.Duration {
	if logger == nil {
		logger = slog.Default()
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		logger.Warn("WEFT_HEARTBEAT_INTERVAL invalid, using default", "raw", raw, "default", defaultVal)
		return defaultVal
	}
	if d < minHeartbeatInterval {
		logger.Warn("WEFT_HEARTBEAT_INTERVAL below minimum 100ms, clamping", "requested", d, "clamped", minHeartbeatInterval)
		return minHeartbeatInterval
	}
	if d > maxHeartbeatInterval {
		logger.Warn("WEFT_HEARTBEAT_INTERVAL above maximum 60s, clamping", "requested", d, "clamped", maxHeartbeatInterval)
		return maxHeartbeatInterval
	}
	return d
}

func parseHeartbeatMaxMisses(raw string, defaultVal int, logger *slog.Logger) int {
	if logger == nil {
		logger = slog.Default()
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		logger.Warn("WEFT_HEARTBEAT_MAX_MISSES invalid, using default", "raw", raw, "default", defaultVal)
		return defaultVal
	}
	if n < 1 {
		logger.Warn("WEFT_HEARTBEAT_MAX_MISSES below minimum 1, clamping", "requested", n, "clamped", 1)
		return 1
	}
	return n
}
