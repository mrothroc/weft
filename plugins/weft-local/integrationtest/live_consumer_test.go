package integrationtest

import (
	"context"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// alwaysLiveConsumerTest is a permissive TaskConsumerLiveness double: it always
// reports a worker that pulsed just now. The integration tests below exercise
// redispatch for other reasons (escalation flow, work-session attachment), so
// they wire this to satisfy the fail-closed dispatch-consumer guard, which would
// otherwise refuse every redispatch for lack of a recorded worker pulse. The
// guard's own refusal behavior is pinned by
// internal/mcp/daemon_redispatch_consumer_liveness_test.go.
type alwaysLiveConsumerTest struct{}

func (alwaysLiveConsumerTest) LastConsumerPulse(_ context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	now := time.Now()
	return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot, LastSeen: &now, Found: true}, nil
}

// ProviderName names the daemon provider this double stands in for; the refusal
// text requires a provider name, so every double must supply one.
func (alwaysLiveConsumerTest) ProviderName() string { return "weft-local" }

func liveConsumer() consumerliveness.Client { return alwaysLiveConsumerTest{} }
