package consumerliveness

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Evaluate produces one verdict and explanation from one pulse
// read and one clock instant. Restart latches remain errors; ordinary provider
// failures yield an unavailable report.
func Evaluate(ctx context.Context, root string, client Client, policy Policy) (Report, error) {
	r := Report{ProjectRoot: root, StaleAfterSeconds: policy.EffectiveStaleAfter().Seconds(), State: StateUnavailable}
	r.Provider = "none configured"
	if client != nil {
		r.Provider = client.ProviderName()
		if r.Provider == "" {
			r.Provider = "unknown"
		}
	}
	if root == "" {
		r.Detail = "no project root configured for this daemon, so worker liveness cannot be checked"
		return r, nil
	}
	if client == nil {
		r.Detail = "no liveness client configured"
		return r, nil
	}
	res, err := client.LastConsumerPulse(ctx, root)
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(err, &restart) && restart.DaemonRestartRequired() {
		return Report{}, err
	}
	if err != nil {
		r.Detail = fmt.Sprintf("liveness unavailable: %v", err)
		return r, nil
	}
	if !res.Found || res.LastSeen == nil {
		r.State = StateAbsent
		r.Detail = "no worker pulse recorded: never registered, or deregistered on a clean shutdown"
		return r, nil
	}
	now := policy.NowTime()
	age := now.Sub(*res.LastSeen)
	seconds := age.Seconds()
	r.WorkerID = res.WorkerID
	r.LastSeen = res.LastSeen
	r.AgeSeconds = &seconds
	if policy.IsStaleAt(*res.LastSeen, now) {
		r.State = StateStale
		r.Detail = fmt.Sprintf("last pulse %s ago", age.Round(time.Second))
		return r, nil
	}
	r.State = StateLive
	r.DispatchAdmitted = true
	return r, nil
}
