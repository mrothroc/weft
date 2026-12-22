package pluginserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync/atomic"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

const maxWaitingRequests = 8

type queuedRequest struct {
	longGate bool
	finished atomic.Bool
	ctx      context.Context
	cancel   context.CancelFunc
	id       string
	order    requestOrder
	run      func()
	stop     func() bool
	refusing bool
	wait     string
}

type requestQueue struct {
	waiting   chan struct{}
	incoming  chan *queuedRequest
	completed chan *queuedRequest
	wakeup    chan struct{}
	done      chan struct{}
}

func newRequestQueue() *requestQueue {
	return &requestQueue{
		waiting:   make(chan struct{}, maxWaitingRequests),
		incoming:  make(chan *queuedRequest),
		completed: make(chan *queuedRequest, maxConcurrentRequests+maxWaitingRequests),
		wakeup:    make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
}

// Take a waiting slot before reading the next frame. The reader returns it for
// control frames, or transfers it to the queue for an accepted request.
func (q *requestQueue) reserve(ctx context.Context) error {
	select {
	case q.waiting <- struct{}{}:
		return nil
	default:
		slog.DebugContext(ctx, "plugin request admission paused", "reason", "waiting_limit")
	}
	select {
	case q.waiting <- struct{}{}:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (q *requestQueue) release() { <-q.waiting }

func (q *requestQueue) deadlineChanged() {
	select {
	case q.wakeup <- struct{}{}:
	default:
	}
}

// One owner determines eligibility in reader order. Completion includes the
// final write, so the next request cannot overtake an earlier handler's reply.
func (q *requestQueue) serve(s *serveSession) {
	defer close(q.done)
	input := q.incoming
	intakeDone := s.intake.Done()
	var pending []*queuedRequest
	active := make(map[*queuedRequest]struct{})
	for {
		if s.intake.Err() != nil {
			pending = q.discard(pending)
			intakeDone = nil
		} else {
			pending = q.startReady(s, pending, active)
		}
		if input == nil && len(pending) == 0 && len(active) == 0 {
			return
		}
		select {
		case request, ok := <-input:
			if !ok {
				input = nil
				continue
			}
			request.stop = context.AfterFunc(request.ctx, q.deadlineChanged)
			pending = append(pending, request)
		case request := <-q.completed:
			if request.refusing {
				pending = slices.DeleteFunc(pending, func(r *queuedRequest) bool { return r == request })
				q.release()
			}
			delete(active, request)
		case <-q.wakeup:
		case <-intakeDone:
		}
	}
}

func (q *requestQueue) discard(pending []*queuedRequest) []*queuedRequest {
	return slices.DeleteFunc(pending, func(r *queuedRequest) bool {
		if r.refusing {
			return false // The response still owns its waiting slot.
		}
		r.stop()
		r.cancel()
		q.release()
		return true
	})
}

func (q *requestQueue) startReady(s *serveSession, pending []*queuedRequest, active map[*queuedRequest]struct{}) []*queuedRequest {
	// Expiration only schedules a response, never a handler. Keep the waiting
	// slot until the writer acknowledges it, even behind a running request.
	for _, r := range pending {
		if err := r.ctx.Err(); err != nil && !r.refusing {
			r.refusing = true
			r.stop()
			go q.run(r, func() { _ = s.send(s.output, requestErrorResponse(r.id, err)) })
		}
	}

	observers, longGates := 0, 0
	blocked := make(map[orderingKey]bool)
	for r := range active {
		// A returned handler no longer reserves capacity, but it stays in
		// active until its reply and completion report are done so ordering,
		// the global barrier and the hard limit are unchanged.
		if !r.finished.Load() {
			if r.longGate {
				longGates++
			}
			if r.order.observer {
				observers++
			}
		}
		if r.order.global {
			for _, waiting := range pending {
				waiting.noteWait("global_barrier")
			}
			return pending
		}
		for _, key := range r.order.keys {
			blocked[key] = true
		}
	}
	for index := 0; index < len(pending); {
		r := pending[index]
		if s.intake.Err() != nil {
			break
		}
		// Reserve one handler slot for a writer. As with deadline refusals,
		// the waiting slot remains owned until the response is acknowledged.
		if (r.order.observer || r.longGate) && observers+longGates >= maxConcurrentRequests-1 && !r.refusing {
			r.refusing = true
			r.stop()
			go q.run(r, func() {
				if r.longGate {
					_ = s.send(s.output, requestErrorResponse(r.id, gateBusy("verification capacity reserved for other handlers")))
					return
				}
				_ = s.send(s.output, protocolErrorResponse(r.id, "RESOURCE_EXHAUSTED", "too many concurrent decision waits"))
			})
		}
		blockers := len(active)
		if r.order.settlement {
			blockers -= observers
		}
		if r.order.global && (index != 0 || blockers != 0 || r.refusing) {
			for _, waiting := range pending[index:] {
				waiting.noteWait("global_barrier")
			}
			break
		}
		if len(active) == maxConcurrentRequests {
			for _, waiting := range pending[index:] {
				waiting.noteWait("handler_limit")
			}
			break
		}
		conflict := r.refusing
		for _, key := range r.order.keys {
			if blocked[key] {
				conflict = true
			}
		}
		// Earlier pending requests hold all their keys even while waiting.
		for _, key := range r.order.keys {
			blocked[key] = true
		}
		if conflict {
			index++
			continue
		}
		// A deadline can expire after the scan above. Dispatch checks its
		// context again before calling a handler.
		r.stop()
		active[r] = struct{}{}
		if r.longGate {
			longGates++
		}
		if r.order.observer {
			observers++
		}
		pending = slices.Delete(pending, index, index+1)
		q.release()
		go q.run(r, r.run)
		if r.order.global {
			for _, waiting := range pending {
				waiting.noteWait("global_barrier")
			}
			break
		}
	}
	return pending
}

func (q *requestQueue) run(request *queuedRequest, run func()) {
	run()
	request.cancel()
	q.completed <- request
}

func (r *queuedRequest) noteWait(reason string) {
	if r.wait == reason {
		return
	}
	r.wait = reason
	slog.DebugContext(r.ctx, "plugin request waiting", "reason", reason)
}

func (s *Server) queueRequest(session *serveSession, ctx context.Context, cancel context.CancelFunc, req transport.Request) error {
	// Scheduling hint only. The handler still strictly decodes the full request.
	var key struct {
		GateName string `json:"gate_name"`
	}
	longGate := req.Component == "gates" && req.Method == "evaluate" && json.Unmarshal(req.Params, &key) == nil && key.GateName == gatecatalog.Verification
	request := &queuedRequest{
		longGate: longGate,
		ctx:      ctx, cancel: cancel, id: req.RequestID,
		order: s.requestOrder(req),
	}
	request.run = func() { s.respond(session, ctx, req, func() { request.finished.Store(true) }) }
	select {
	case session.queue.incoming <- request:
		return nil
	case <-session.intake.Done():
		cancel()
		session.queue.release()
		return context.Cause(session.intake)
	}
}
