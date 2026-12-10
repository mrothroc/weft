//go:build unix

package capstones

import "testing"

// asSentinels records the arms that are NOT reachable through the built binary,
// with the reason and the unit test that pins the fix. A skip is not a proof;
// these are honest markers so the gap stays auditable instead of implied.
func asSentinels(t *testing.T) {
	for _, s := range []struct{ name, reason string }{
		{
			"g_cancelled_terminal_request_releases_lease",
			"the stdio protocol has no cancel frame (core/plugin/transport/envelope.go carries only request, response, progress, init, init_response and shutdown), so a host cancellation is never transmitted to the plugin. In-flight tasks run on a context derived from context.Background() (core/worker/loop.go: taskCtx), cancelled only by the worker's 30s drain timeout; that timeout racing a terminal report is real but not deterministic, so a subtest would be a flaky coin-flip rather than a proof. The fix is pinned at the in-process seam where the request context CAN be pre-cancelled: plugins/weft-local/pluginserver TestDaemonWorker_TerminalReportCommitsUnderCancelledRequest.",
		},
	} {
		t.Run("sentinel_"+s.name, func(t *testing.T) { t.Skip("HONEST SENTINEL: " + s.reason) })
	}
}
