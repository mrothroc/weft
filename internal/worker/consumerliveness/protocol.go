package consumerliveness

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/daemon/daemonproto"
)

// ProtocolClient implements Client by routing through
// the daemon component. It is the read counterpart to ProtocolEnqueuer: the
// enqueuer puts a task on the queue, this asks whether a worker will take it.
type ProtocolClient struct {
	invoke       func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	providerName func() string
}

// NewProtocolClient creates a Client backed by the
// daemon component. providerName is resolved at CALL time (not construction):
// the active daemon owner can change after boot, and a refusal must name the
// provider that is failing NOW.
func NewProtocolClient(invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error), providerName func() string) *ProtocolClient {
	return &ProtocolClient{invoke: invoke, providerName: providerName}
}

// ProviderName implements Client. A nil func or an empty result
// reports "unknown" rather than "": the refusal text interpolates this value,
// and a caller that sees a provider-less daemon component should still get a
// readable cause. Callers that need the "none configured" wording (no client at
// all) are handled by the guard itself, not here.
func (c *ProtocolClient) ProviderName() string {
	if c == nil || c.providerName == nil {
		return "unknown"
	}
	if name := c.providerName(); name != "" {
		return name
	}
	return "unknown"
}

// LastConsumerPulse implements Client. A nil receiver or nil
// invoke is reported as an error rather than a zero result, so a caller that
// fails closed cannot accidentally read the absence of a client as the absence
// of a consumer.
func (c *ProtocolClient) LastConsumerPulse(ctx context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	if c == nil || c.invoke == nil {
		return daemonproto.WorkerLivenessResult{}, fmt.Errorf("worker liveness unavailable: no daemon component configured")
	}
	params, err := json.Marshal(daemonproto.WorkerLivenessParams{ProjectRoot: projectRoot})
	if err != nil {
		return daemonproto.WorkerLivenessResult{}, fmt.Errorf("marshal worker liveness request: %w", err)
	}
	raw, err := c.invoke(ctx, daemonproto.MethodWorkerLiveness, params)
	if err != nil {
		return daemonproto.WorkerLivenessResult{}, fmt.Errorf("daemon worker liveness: %w", err)
	}
	var out daemonproto.WorkerLivenessResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return daemonproto.WorkerLivenessResult{}, fmt.Errorf("decode worker liveness: %w", err)
	}
	return out, nil
}
