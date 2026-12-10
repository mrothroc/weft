package worker

import (
	"context"
	"wefthq.dev/weft/core/executor"
)

func (o *leaseRenewalObserver) runSubscription(ref executor.LeaseRef, s *renewalSubscription) {
	defer close(s.done)
	defer s.cancel()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.cue:
		}
		for {
			o.mu.Lock()
			if s.ctx.Err() != nil {
				s.pending = nil
				o.mu.Unlock()
				return
			}
			if s.deciding {
				o.mu.Unlock()
				break
			}
			record := s.pending
			frontierAttempt := s.frontier != nil && s.repair
			if frontierAttempt {
				if (s.persisted == s.frontier.epoch && s.err == nil && !s.forceReplay) || s.frontierAttempts == 0 {
					s.pending = nil
					o.mu.Unlock()
					return
				}
				record = s.frontier
				s.frontierAttempts--
			}
			if record == nil {
				closed := s.closing
				o.mu.Unlock()
				if closed {
					return
				}
				break
			}
			s.pending = nil
			s.working = true
			parent, budget := s.ctx, s.budget
			if frontierAttempt {
				parent = s.frontierContext
			}
			o.mu.Unlock()
			var ctx context.Context
			var cancel context.CancelFunc
			if frontierAttempt {
				ctx, cancel = context.WithCancel(parent)
			} else {
				ctx, cancel = context.WithTimeout(parent, budget)
			}
			err := s.sink(ctx, record.reply)
			cancel()
			o.mu.Lock()
			s.working = false
			s.attempted = true
			s.lastAttempt = record.epoch
			previousErr := s.err
			s.err = err
			// An already-admitted frontier write counts toward its finite allowance.
			if !frontierAttempt && s.frontier != nil && record.epoch == s.frontier.epoch {
				s.frontierAttempts--
			}
			if err == nil {
				s.persisted = record.epoch
				s.anchor = record.reply.ServerTime
				if s.frontier != nil && record.epoch == s.frontier.epoch {
					s.forceReplay = false
				}
				if s.persisted == o.epochs[ref] || (s.frontier != nil && s.persisted == s.frontier.epoch) {
					delete(o.stale, ref)
				}
			} else {
				o.stale[ref] = true
			}
			closed := s.closing && s.pending == nil && !s.repair && !s.deciding
			o.mu.Unlock()
			if err != nil && previousErr == nil {
				logWorkspaceRenewalWriteFailure(ref, err)
			}
			if closed {
				return
			}
		}
	}
}
