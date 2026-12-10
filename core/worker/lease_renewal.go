package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

// LeaseRenewal acknowledges finite authority for the unchanged acquisition.
// ServerTime anchors ExpiresAt; neither liveness nor an RPC success is authority.
type LeaseRenewal struct {
	Lease      executor.LeaseRef `json:"lease"`
	ServerTime time.Time         `json:"server_time"`
	ExpiresAt  time.Time         `json:"expires_at"`
	// FleetRemaining is the decoded duration from the fleet acknowledgment.
	FleetRemaining time.Duration `json:"-"`
}

// LeaseRenewer is optional at compile time, mandatory for worker admission.
type LeaseRenewer interface {
	RenewLease(context.Context, executor.LeaseRef) (LeaseRenewal, error)
}

// LeaseDecliner compensates refused admission without changing task state.
type LeaseDecliner interface {
	DeclineLease(context.Context, executor.LeaseRef) error
}

// WorkspaceRecoveryHolder fences a retained workspace without reporting a terminal outcome.
type WorkspaceRecoveryHolder interface {
	HoldWorkspaceRecovery(ctx context.Context, ref executor.LeaseRef, reason, locator string) error
}

// MaxResumeRenewalHeartbeatIntervals bounds bootstrap authority when a resumed
// acquisition has no advertised TTL. A finite cadence multiple leaves headroom
// for providers whose lease spans several heartbeats without granting unbounded
// execution authority from a reply alone.
const MaxResumeRenewalHeartbeatIntervals = 20

// minimumInitialRenewalTimeout gives a resumed acquisition's first RPC one second
// of scheduling and transport headroom when a provider requests rapid heartbeats.
// Heartbeat cadence is a liveness frequency, not an RPC latency budget. This
// allowance grants no authority: acknowledgments retain their expiry checks.
const minimumInitialRenewalTimeout = time.Second

// cadenceLatencyBudget is the one place a heartbeat cadence becomes a latency
// allowance: the cadence, never less than minimumInitialRenewalTimeout. A
// provider that asks for rapid heartbeats is asking how often to prove liveness,
// not how fast an RPC or a local record write must finish.
func cadenceLatencyBudget(cadence time.Duration) time.Duration {
	return max(cadence, minimumInitialRenewalTimeout)
}

// activityWriteBudget bounds the workspace activity record write that follows an
// accepted renewal: the cadence allowance capped by the terminal drain budget.
// With the bare cadence as the bound, a write slower than a rapid heartbeat was
// declared failed, the workspace activity was marked stale, and a live run's
// valid result was held for recovery. A write that fails or outlasts this budget
// still marks stale. The renewal event pump keeps its own cadence-bounded
// delivery: a missed diagnostic event marks nothing stale, and run events share
// one ordered delivery slot that a longer diagnostic delivery would hold.
func activityWriteBudget(cadence time.Duration) time.Duration {
	return min(cadenceLatencyBudget(cadence), executor.TerminalDrainBudget)
}

// renewalMargin is the part of a validity window never spent waiting.
func renewalMargin(validity time.Duration) time.Duration {
	return min(validity/100, 100*time.Millisecond)
}

// initialRenewalTimeout bounds the first renewal RPC. A fresh grant is already
// valid for its advertised TTL, so its first renewal gets the window every
// later renewal has: that validity less the margin. Cadence or a fixed second
// was shorter than the queue of peers acquiring through one store writer, and
// admission failed on a valid grant. A resumed acquisition has no advertised
// TTL and keeps the cadence with its one-second floor.
func initialRenewalTimeout(cadence, ttl time.Duration, resume bool) time.Duration {
	if !resume {
		return ttl - renewalMargin(ttl)
	}
	return cadenceLatencyBudget(cadence)
}

type renewalTimer interface {
	Stop() bool
}

type renewalController struct {
	fleet          bool
	handle         *LeaseHandle
	renewer        LeaseRenewer
	observer       *leaseRenewalObserver
	cadence        time.Duration
	attempt        sync.Mutex
	queued         atomic.Bool
	mu             sync.Mutex
	entryRequested chan struct{}
	entryWaiters   int
	deadline       time.Time
	validity       time.Duration
	ceiling        time.Duration
	timer          renewalTimer
	now            func() time.Time
	schedule       func(time.Duration, func()) renewalTimer
	settlement     <-chan struct{}
	requestContext func(context.Context, time.Time) (context.Context, context.CancelFunc)
	epoch          uint64
	stopped        bool
	initialized    bool
}

func newRenewalController(h *LeaseHandle, r LeaseRenewer, c time.Duration, wallClock ...func() time.Time) *renewalController {
	var controller *renewalController
	now, requestContext := time.Now, context.WithDeadline
	if len(wallClock) != 0 {
		now = wallClock[0]
	}
	realSchedule := func(d time.Duration, f func()) renewalTimer { return time.AfterFunc(d, f) }
	schedule := realSchedule
	if source := execproc.TimeoutSourceFromContext(h.Context(), "worker-watchdog", h.binding.ExecutionID); source != nil {
		clock := &controlledRenewalClock{}
		now, requestContext = clock.now, clock.requestContext
		schedule = func(d time.Duration, f func()) renewalTimer {
			fired := source(d)
			if fired == nil {
				clock.reset()
				return realSchedule(d, f)
			}
			return clock.schedule(controller.deadline, fired, f)
		}
	}
	elapsed, fleet := r.(interface{ FleetElapsedNow() time.Time })
	if fleet {
		now = elapsed.FleetElapsedNow
		requestContext = context.WithDeadline
		// Go timers can pause during suspend. Sample elapsed time regularly
		// while a grant is active and again at each effect boundary.
		schedule = func(d time.Duration, f func()) renewalTimer {
			return realSchedule(min(d, 100*time.Millisecond), f)
		}
	}
	controller = &renewalController{fleet: fleet, handle: h, renewer: r, cadence: c, entryRequested: make(chan struct{}), now: now, settlement: h.renewalSettled, requestContext: requestContext, schedule: schedule}
	context.AfterFunc(h.Context(), controller.stop)
	return controller
}

func newRenewalControllerWithWallClock(h *LeaseHandle, r LeaseRenewer, c time.Duration, wallClock func() time.Time) *renewalController {
	return newRenewalController(h, r, c, wallClock)
}

var errFleetPriorDeadline = errors.New("renewal crossed the previous confirmed deadline")

func fleetRenewalDeadline(start, receipt, prior time.Time, remaining time.Duration) (time.Time, error) {
	if !prior.IsZero() && !receipt.Before(prior) {
		return time.Time{}, errFleetPriorDeadline
	}
	return FleetLeaseDeadline(start, receipt, remaining)
}

// FleetLeaseDeadline bounds a duration acknowledgment from the pre-request
// sample. Both samples must come from the same suspend-inclusive clock.
func FleetLeaseDeadline(start, receipt time.Time, remaining time.Duration) (time.Time, error) {
	deadline := start.Add(remaining - renewalMargin(remaining))
	if remaining <= 0 || start.IsZero() || receipt.IsZero() || receipt.Before(start) || !receipt.Before(deadline) {
		return time.Time{}, errors.New("fleet validity exhausted or invalid")
	}
	return deadline, nil
}

var fleetClockAnchor = sync.OnceValues(func() (time.Time, time.Duration) {
	wall := time.Now()
	elapsed, err := fleetElapsedTime()
	if err != nil {
		return time.Time{}, 0
	}
	return wall, elapsed
})

// FleetElapsedNow uses an arbitrary local origin. Use differences between its
// samples for authority; a zero reading means the elapsed clock is unavailable.
func FleetElapsedNow() time.Time {
	origin, base := fleetClockAnchor()
	elapsed, err := fleetElapsedTime()
	if err != nil || origin.IsZero() || elapsed < base {
		return time.Time{}
	}
	return origin.Add(elapsed - base)
}

type controlledRenewalClock struct {
	mu    sync.Mutex
	value time.Time
	epoch *controlledRenewalEpoch
}

type controlledRenewalEpoch struct {
	expired  bool
	requests map[*controlledRenewalDeadline]context.CancelCauseFunc
}

func (c *controlledRenewalClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.value.IsZero() {
		return time.Now()
	}
	return c.value
}

func (c *controlledRenewalClock) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value = time.Time{}
	c.epoch = nil
}

type controlledWatchdog struct {
	pending atomic.Bool
	stop    chan struct{}
	done    chan struct{}
}

func (w *controlledWatchdog) Stop() bool {
	if !w.pending.CompareAndSwap(true, false) {
		return false
	}
	close(w.stop)
	<-w.done
	return true
}

func (c *controlledRenewalClock) schedule(deadline time.Time, fired <-chan struct{}, expire func()) renewalTimer {
	c.mu.Lock()
	epoch := &controlledRenewalEpoch{requests: make(map[*controlledRenewalDeadline]context.CancelCauseFunc)}
	c.epoch = epoch
	if c.value.IsZero() {
		c.value = time.Now()
	}
	c.mu.Unlock()
	w := &controlledWatchdog{stop: make(chan struct{}), done: make(chan struct{})}
	w.pending.Store(true)
	go func() {
		select {
		case <-w.stop:
			close(w.done)
		case <-fired:
			if !w.pending.CompareAndSwap(true, false) {
				close(w.done)
				return
			}
			c.mu.Lock()
			if c.epoch == epoch {
				c.value = deadline
			}
			epoch.expired = true
			for _, cancel := range epoch.requests {
				cancel(context.DeadlineExceeded)
			}
			c.mu.Unlock()
			// A callback must never join while the controller lock is held.
			close(w.done)
			expire()
		}
	}()
	return w
}

type controlledRenewalDeadline struct {
	context.Context
	deadline time.Time
}

func (d controlledRenewalDeadline) Deadline() (time.Time, bool) { return d.deadline, true }
func (d controlledRenewalDeadline) Err() error {
	if context.Cause(d.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return d.Context.Err()
}

func (c *controlledRenewalClock) requestContext(parent context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	epoch := c.epoch
	if epoch == nil {
		c.mu.Unlock()
		return context.WithDeadline(parent, deadline)
	}
	if earlier, ok := parent.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	child, cancel := context.WithCancelCause(parent)
	request := &controlledRenewalDeadline{child, deadline}
	if epoch.expired {
		cancel(context.DeadlineExceeded)
	} else {
		epoch.requests[request] = cancel
	}
	c.mu.Unlock()
	return request, func() {
		cancel(context.Canceled)
		c.mu.Lock()
		delete(epoch.requests, request)
		c.mu.Unlock()
	}
}

func (c *renewalController) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.epoch++
	if c.timer != nil {
		c.timer.Stop()
	}
}

func (c *renewalController) unavailable(err error) error {
	c.handle.loseRenewal(executor.LeaseLossRenewalUnavailable, err)
	// A losing late callback is discarded after acceptance or retirement;
	// returning its transport cause would undo the confirmed-outcome latch.
	return c.handle.LossError()
}

func (c *renewalController) admit(ttl time.Duration, resume bool) error {
	c.mu.Lock()
	if c.initialized {
		c.mu.Unlock()
		if loss := c.handle.LossError(); loss != nil {
			return loss
		}
		return errors.New("lease renewal admission was already attempted")
	}
	c.initialized = true
	c.mu.Unlock()
	if err := c.handle.Check(); err != nil {
		return err
	}

	if c.renewer == nil {
		return c.unavailable(errors.New("worker refuses execution: worker_renew is unavailable from the lease provider"))
	}
	if c.cadence <= 0 {
		return c.unavailable(errors.New("renewal requires a positive registered heartbeat interval"))
	}
	if c.handle.binding.Lease.Token == "" || c.handle.binding.Lease.Generation == "" {
		return c.unavailable(errors.New("renewal requires the captured complete lease reference"))
	}
	if resume {
		if c.cadence > time.Duration(math.MaxInt64/MaxResumeRenewalHeartbeatIntervals) {
			return c.unavailable(errors.New("resume renewal ceiling overflows duration"))
		}
		c.mu.Lock()
		c.ceiling = c.cadence * MaxResumeRenewalHeartbeatIntervals
		c.mu.Unlock()
	} else if ttl <= 0 {
		return c.unavailable(errors.New("fresh acquisition requires an advertised positive lease TTL"))
	}
	c.mu.Lock()
	c.validity = ttl
	c.mu.Unlock()
	return c.renew(true, resume)
}

func (c *renewalController) renew(initial, resume bool) error {
	_, err := c.renewWithConfirmation(initial, resume, false)
	return err
}

// confirmEntry wakes a heartbeat in backoff. An RPC already sent keeps the
// serialization slot until it returns; entry always issues its own request.
func (c *renewalController) confirmEntry() (bool, error) {
	c.mu.Lock()
	if c.entryWaiters == 0 {
		close(c.entryRequested)
	}
	c.entryWaiters++
	c.mu.Unlock()
	return c.renewWithConfirmation(false, false, true)
}

// renewWithConfirmation serializes attempts for one grant only. No registry or handle lock is
// held over provider I/O; the independent watchdog remains able to revoke it.
func (c *renewalController) renewWithConfirmation(initial, resume, entry bool) (bool, error) {
	c.attempt.Lock()
	defer c.attempt.Unlock()
	c.mu.Lock()
	var entryRequested <-chan struct{}
	if entry {
		c.entryWaiters--
		if c.entryWaiters == 0 {
			c.entryRequested = make(chan struct{})
		}
	} else if !initial {
		if c.entryWaiters != 0 {
			c.mu.Unlock()
			return false, c.handle.LossError()
		}
		entryRequested = c.entryRequested
	}
	if c.stopped {
		c.mu.Unlock()
		return false, c.handle.LossError()
	}
	c.handle.mu.Lock()
	active := c.handle.state == leaseActive && !c.handle.outcome.Accepted()
	var completed chan struct{}
	if active {
		completed = make(chan struct{})
		c.handle.attemptDone = completed
	}
	c.handle.mu.Unlock()
	if !active {
		c.mu.Unlock()
		return false, c.handle.LossError()
	}
	defer func() {
		c.handle.mu.Lock()
		if c.handle.attemptDone == completed {
			c.handle.attemptDone = nil
		}
		close(completed)
		c.handle.mu.Unlock()
	}()
	bound := c.validity
	c.mu.Unlock()
	reply, start, requestErr := c.requestRenewal(initial, resume, entryRequested)
	if errors.Is(requestErr, errRenewalAbandoned) {
		c.handle.expireConfirmedAuthority()
		return false, c.handle.LossError()
	}
	if requestErr != nil {
		return false, requestErr
	}
	if reply.err != nil {
		if !initial && executor.IsRenewalTransient(reply.err, c.handle.binding) {
			c.handle.expireConfirmedAuthority()
			return false, c.handle.LossError()
		}
		if loss := c.matchingLoss(reply.err); loss != nil {
			c.handle.loseRenewalRefusal(loss, reply.err)
		} else {
			c.handle.loseRenewal(executor.LeaseLossRenewalUnavailable, reply.err)
		}
		return false, c.handle.LossError()
	}
	ack := reply.ack
	validity := ack.ExpiresAt.Sub(ack.ServerTime)
	validTimes := !ack.ServerTime.IsZero() && !ack.ExpiresAt.IsZero() && ack.ServerTime.Add(validity).Equal(ack.ExpiresAt)
	if c.fleet {
		validity = ack.FleetRemaining
		validTimes = ack.ServerTime.IsZero() && ack.ExpiresAt.IsZero()
	}
	if ack.Lease != c.handle.binding.Lease || !validTimes || validity <= 0 {
		return false, c.unavailable(errors.New("invalid matching finite renewal acknowledgment"))
	}
	if c.ceiling > 0 && validity > c.ceiling {
		slog.Warn("resume renewal validity exceeds ceiling", "validity", validity, "ceiling", c.ceiling)
		return false, c.unavailable(fmt.Errorf("resume renewal validity %s exceeds ceiling %s", validity, c.ceiling))
	}
	if bound > 0 && validity > bound {
		return false, c.unavailable(errors.New("renewal exceeds advertised lease validity"))
	}
	deadline := start.Add(validity - renewalMargin(validity))
	if !c.fleet && !c.now().Before(deadline) {
		return false, c.unavailable(errors.New("renewal validity exhausted during RPC"))
	}
	c.mu.Lock()
	c.handle.mu.Lock()
	if c.stopped || c.handle.state != leaseActive || c.handle.outcome.Accepted() {
		c.handle.mu.Unlock()
		c.mu.Unlock()
		return false, c.handle.LossError()
	}
	if c.fleet {
		var err error
		deadline, err = fleetRenewalDeadline(start, c.now(), c.deadline, validity)
		if err != nil {
			c.handle.mu.Unlock()
			c.mu.Unlock()
			if errors.Is(err, errFleetPriorDeadline) {
				return false, c.expiredRenewal()
			}
			return false, c.unavailable(err)
		}
	} else if !initial && !c.now().Before(c.deadline) {
		c.handle.mu.Unlock()
		c.mu.Unlock()
		c.handle.loseRenewal(executor.LeaseLossExpired, errors.New("renewal crossed the previous confirmed deadline"))
		return false, c.handle.LossError()
	}
	if initial && resume {
		c.validity = validity
	}
	c.deadline = deadline
	c.handle.authorityDeadline = deadline
	c.handle.authorityNow = c.now
	if c.fleet {
		c.handle.authorityNow = func() time.Time {
			if now := c.now(); !now.IsZero() {
				return now
			}
			return deadline
		}
	}
	c.epoch++
	epoch := c.epoch
	if c.timer != nil {
		c.timer.Stop()
	}
	c.handle.mu.Unlock()
	var watchdog func()
	watchdog = func() {
		c.mu.Lock()
		if c.stopped || c.epoch != epoch {
			c.mu.Unlock()
			return
		}
		if c.fleet {
			if now := c.now(); !now.IsZero() && now.Before(deadline) {
				c.timer = c.schedule(deadline.Sub(now), watchdog)
				c.mu.Unlock()
				return
			}
		}
		c.stopped = true
		c.mu.Unlock()
		c.handle.loseRenewal(executor.LeaseLossExpired, errors.New("confirmed lease deadline expired without renewal"))
	}
	c.timer = c.schedule(deadline.Sub(c.now()), watchdog)
	// Publish only metadata under the controller lock so readiness can capture
	// one accepted/published frontier. Physical callbacks remain asynchronous.
	if c.observer != nil {
		c.observer.recordAccepted(ack, epoch)
	}
	c.mu.Unlock()
	return true, nil
}

func (c *renewalController) matchingLoss(err error) *executor.LeaseLostError {
	var loss *executor.LeaseLostError
	if errors.As(err, &loss) && loss != nil && loss.Loss.Lease == c.handle.binding.Lease && loss.Loss.ExecutionID == c.handle.binding.ExecutionID && loss.Loss.TaskID == c.handle.binding.TaskID && validLossReason(loss.Loss.Reason) {
		return loss
	}
	return nil
}
