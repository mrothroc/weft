package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func omegaSince(value string, now time.Time) (time.Time, bool) {
	if value == "" {
		return now.Add(-service.OmegaWindow), true
	}
	if ts, err := time.Parse(time.RFC3339, value); err == nil {
		return ts, true
	}
	if days, ok := strings.CutSuffix(value, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 32)
		if err != nil || n == 0 || n > uint64((1<<63-1)/(24*time.Hour)) {
			return time.Time{}, false
		}
		return now.Add(-time.Duration(n) * 24 * time.Hour), true
	}
	d, err := time.ParseDuration(value)
	return now.Add(-d), err == nil && d > 0
}

func (b *daemonDispatchMCPBackend) handleMetrics(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var q daemonproto.MetricsParams
	if err := daemonproto.DecodeParams(params, &q, "metrics"); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	since, ok := omegaSince(q.Since, now)
	if !ok {
		return nil, workerProtocolError("INVALID_PARAMS", "invalid metrics since")
	}
	scores, err := b.taskSvc.EngineOmega(ctx, q, since, now)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) && q.ProjectID != "" {
			return nil, workerProtocolError("NOT_FOUND", fmt.Sprintf("project %s not found", q.ProjectID))
		}
		return nil, workerProtocolError("INTERNAL", "gate evaluation metrics unavailable")
	}
	return daemonproto.MarshalResult(scores, "metrics")
}
