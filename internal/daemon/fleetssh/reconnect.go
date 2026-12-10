package fleetssh

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	initialBackoff     = time.Second
	maxBackoff         = 30 * time.Second
	defaultStableReady = 30 * time.Second
)

type ReconnectClock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
}

type ReconnectPolicy struct {
	Clock       ReconnectClock
	RandFloat64 func() float64
	StableReady time.Duration
}

// Reconnect returns a definitive refusal to the enrollment owner, which parks
// that enrollment until configuration changes or an operator retries it.
// Each attempt owns the entire channel lifetime and reports readiness once.
func Reconnect(ctx context.Context, enrollment Enrollment, policy ReconnectPolicy, attempt func(context.Context, Enrollment, func()) error) error {
	if attempt == nil {
		return refusalCode(codeSSHConfig)
	}
	if policy.Clock == nil {
		policy.Clock = wallClock{}
	}
	if policy.RandFloat64 == nil {
		policy.RandFloat64 = rand.Float64
	}
	if policy.StableReady <= 0 {
		policy.StableReady = defaultStableReady
	}
	window := initialBackoff
	for ctx.Err() == nil {
		var readyAt time.Time
		var ready bool
		var mu sync.Mutex
		err := attempt(ctx, enrollment, func() {
			mu.Lock()
			defer mu.Unlock()
			if !ready {
				readyAt, ready = policy.Clock.Now(), true
			}
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isDefinitive(errorCode(err)) {
			return err
		}
		mu.Lock()
		stable := ready && policy.Clock.Now().Sub(readyAt) >= policy.StableReady
		mu.Unlock()
		if stable {
			window = initialBackoff
		}
		sample := policy.RandFloat64()
		if !(sample >= 0 && sample <= 1) {
			return refusalCode(codeSSHConfig)
		}
		delay := window/2 + time.Duration(float64(window/2)*sample)
		if err := policy.Clock.Sleep(ctx, delay); err != nil {
			return err
		}
		window = min(2*window, maxBackoff)
	}
	return ctx.Err()
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
