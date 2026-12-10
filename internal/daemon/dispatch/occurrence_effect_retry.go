package dispatch

import (
	"context"
	"errors"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// effectBusyBackoff is the pause between attempts on a contended occurrence.
const effectBusyBackoff = 10 * time.Millisecond

// withOccurrenceEffectRetry runs effect under the occurrence effect lock and
// retries the store's typed busy refusal, whether the lock or the effect
// reported it, within dispatchCleanupGrace. Contention that outlasts the grace
// is the typed busy refusal for the same admission key. That includes a grace
// expiry the lock reports as the bare context error before effect began: once
// an earlier attempt was contended, the deadline cut a contention wait and
// nothing else. Any other result, including an error from effect itself,
// keeps its own meaning.
func (s *Service) withOccurrenceEffectRetry(ctx context.Context, r admissionstore.Record, effect func() error) error {
	wait, cancel := execproc.TimeoutContext(ctx, dispatchCleanupGrace, nil)
	defer cancel()
	contended := false
	for {
		entered := false
		err := s.journal().WithOccurrenceEffectLock(wait, r, func() error {
			entered = true
			return effect()
		})
		if contended && !entered && wait.Err() != nil && errors.Is(err, wait.Err()) {
			return errors.Join(admissionstore.ErrEffectBusy, err)
		}
		if !errors.Is(err, admissionstore.ErrEffectBusy) {
			return err
		}
		contended = true
		if !s.backoffEffect(wait) {
			return errors.Join(admissionstore.ErrEffectBusy, wait.Err())
		}
	}
}

// backoffEffect pauses before the next contended attempt and reports false if
// the grace ended first.
func (s *Service) backoffEffect(wait context.Context) bool {
	if s.effectBackoff != nil {
		return s.effectBackoff(wait)
	}
	timer := time.NewTimer(effectBusyBackoff)
	defer timer.Stop()
	select {
	case <-wait.Done():
		return false
	case <-timer.C:
		return true
	}
}
