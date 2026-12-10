package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// ProducerTimer and ProducerClock keep wake scheduling on one coherent clock.
// Provider-confirmed grants, never this clock, authorize execution.
type ProducerTimer interface {
	Chan() <-chan time.Time
	Stop() bool
	Reset(time.Duration) bool
}
type ProducerClock interface {
	Now() time.Time
	NewTimer(time.Duration) ProducerTimer
}
type producerWallClock struct{}

func (producerWallClock) Now() time.Time { return time.Now() }
func (producerWallClock) NewTimer(d time.Duration) ProducerTimer {
	return producerWallTimer{time.NewTimer(d)}
}

type producerWallTimer struct{ *time.Timer }

func (t producerWallTimer) Chan() <-chan time.Time { return t.C }

// ProducerDeps has no executor, local runner, throttle or terminal reporter.
// Service owns submission and its durable quota; the provider owns the frontier.
type ProducerDeps struct {
	Service *dispatch.Service
	Backend dispatch.SchedulerBackend
	Scope   ScopeProvider
	Clock   ProducerClock
}

type Producer struct {
	health  *Health
	config  Config
	deps    ProducerDeps
	id      string
	nextDue *time.Time
	driver  sync.Mutex
}

var ErrProducerRunning = errors.New("scheduler producer already has an active driver")

func NewProducer(cfg Config, deps ProducerDeps) (*Producer, error) {
	if cfg.MaxConcurrent <= 0 || cfg.DispatchInterval <= 0 {
		return nil, fmt.Errorf("scheduler requires positive max_concurrent and dispatch_interval")
	}
	if deps.Service == nil || deps.Backend == nil || deps.Scope == nil {
		return nil, fmt.Errorf("scheduler requires dispatch Service, provider and frontier")
	}
	if deps.Clock == nil {
		deps.Clock = producerWallClock{}
	}
	return &Producer{health: NewHealth(), config: cfg, deps: deps, id: uuid.NewString()}, nil
}

// Pass drives one finite admission cycle using the same event controller as Run.
// Due recovery remains enabled while its one owned submission is in flight.
func (p *Producer) Pass(ctx context.Context) error { return p.drive(ctx, false) }
func (p *Producer) Run(ctx context.Context) error  { return p.drive(ctx, true) }

// Health exposes the producer lifecycle, independent of worker-owned execution.
func (p *Producer) Health() HealthStatus { return p.health.Status() }

type producerSubmissionResult struct {
	submitted  bool
	err        error
	panicValue any
}
type producerSubmission struct {
	cancel     context.CancelFunc
	cleanup    *dispatch.SchedulerCleanupScope
	result     chan producerSubmissionResult
	done       chan struct{}
	stopParent func() bool
	parentDone chan struct{}
}

func (p *Producer) startSubmission(ctx context.Context, contract daemonproto.SchedulerDispatchContractResult, scope []string) *producerSubmission {
	parent := ctx
	ctx, cleanup := dispatch.NewSchedulerInvocationContext(ctx)
	ctx, cancel := context.WithCancel(ctx)
	task := &producerSubmission{cancel: cancel, cleanup: cleanup, result: make(chan producerSubmissionResult, 1), done: make(chan struct{}), parentDone: make(chan struct{})}
	task.stopParent = context.AfterFunc(parent, func() {
		defer close(task.parentDone)
		cleanup.BeginShutdown(p.config.DrainTimeout)
	})
	window := daemonproto.FrontierWindow{IDs: append([]string(nil), scope...)}
	go p.runSubmission(ctx, contract, window, task)
	return task
}

func (p *Producer) runSubmission(ctx context.Context, contract daemonproto.SchedulerDispatchContractResult, window daemonproto.FrontierWindow, task *producerSubmission) {
	var outcome producerSubmissionResult
	defer close(task.done)
	defer func() { outcome.panicValue = recover(); task.result <- outcome }()
	outcome.submitted, outcome.err = p.deps.Service.SubmitSchedulerWindow(ctx, p.deps.Backend, contract, window, p.config.MaxConcurrent, p.id)
}

func (task *producerSubmission) finish() {
	task.cancel()
	if !task.stopParent() {
		<-task.parentDone
	}
	task.cleanup.Close()
}
func (p *Producer) stopSubmission(task *producerSubmission) {
	if task == nil {
		return
	}
	task.cleanup.BeginShutdown(p.config.DrainTimeout)
	task.cancel()
	<-task.done
	task.finish()
	select {
	case outcome := <-task.result:
		if outcome.panicValue != nil {
			panic(outcome.panicValue)
		}
	default:
	}
}
func (p *Producer) wakeDelay() time.Duration {
	delay := p.config.DispatchInterval
	if p.nextDue != nil {
		if due := p.nextDue.Sub(p.deps.Clock.Now()); due < delay {
			delay = max(due, time.Millisecond)
		}
	}
	return delay
}
func (p *Producer) drive(ctx context.Context, continuous bool) error {
	if !p.driver.TryLock() {
		return ErrProducerRunning
	}
	defer p.driver.Unlock()
	if continuous {
		p.health.SetState(StateStarting)
		defer p.health.SetState(StateStopped)
	}
	contractCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	contract, err := p.deps.Service.SchedulerContract(contractCtx, p.deps.Backend)
	cancel()
	if err != nil {
		return err
	}
	var task *producerSubmission
	if continuous {
		p.health.SetState(StateRunning)
	}
	defer func() {
		if continuous {
			p.health.SetState(StateStopping)
		}
		p.stopSubmission(task)
	}()
	timer := p.deps.Clock.NewTimer(p.config.DispatchInterval)
	defer func() {
		timer.Stop()
		select {
		case <-timer.Chan():
		default:
		}
	}()
	needRecovery, eligible := true, false
	attempts := 0
	for {
		if ctx.Err() != nil {
			if continuous {
				return nil
			}
			return ctx.Err()
		}
		if needRecovery {
			next, e := p.deps.Service.ReconcileScheduler(ctx, p.deps.Backend, contract)
			var complete interface{ SchedulerDiscoveryComplete() bool }
			if next != nil || e == nil || errors.As(e, &complete) && complete.SchedulerDiscoveryComplete() {
				p.nextDue = next
			}
			eligible = e == nil
			needRecovery = false
			if e != nil {
				if ctx.Err() != nil {
					if continuous {
						return nil
					}
					return e
				}
				var restart interface{ DaemonRestartRequired() bool }
				if errors.As(e, &restart) && restart.DaemonRestartRequired() {
					return e
				}
				if !continuous && task == nil {
					return e
				}
				p.logRecovery(ctx, e)
			}
		}
		if task == nil && eligible {
			scopeBudget := 5 * time.Second
			if p.nextDue != nil {
				scopeBudget = min(scopeBudget, max(p.nextDue.Sub(p.deps.Clock.Now()), time.Millisecond))
			}
			scopeCtx, stop := context.WithTimeout(ctx, scopeBudget)
			e := p.deps.Scope.Recompute(scopeCtx)
			stop()
			if e != nil {
				if !continuous {
					return e
				}
				p.logRecovery(ctx, e)
				eligible = false
			} else {
				scope := p.deps.Scope.CurrentScope()
				if len(scope) == 0 {
					if !continuous {
						return nil
					}
					eligible = false
				} else if ctx.Err() == nil {
					// A due wake always wins over another frontier Lease.
					if p.nextDue != nil && !p.deps.Clock.Now().Before(*p.nextDue) {
						needRecovery = true
						continue
					}
					task = p.startSubmission(ctx, contract, scope)
				}
			}
		}
		timer.Stop()
		select {
		case <-timer.Chan():
		default:
		}
		timer.Reset(p.wakeDelay())
		var result <-chan producerSubmissionResult
		if task != nil {
			result = task.result
		}
		select {
		case <-ctx.Done():
			if continuous {
				return nil
			}
			return ctx.Err()
		case <-timer.Chan():
			needRecovery = true
		case outcome := <-result:
			<-task.done
			task.finish()
			task = nil
			if outcome.panicValue != nil {
				panic(outcome.panicValue)
			}
			attempts++
			if outcome.err != nil {
				if !continuous {
					return outcome.err
				}
				var restart interface{ DaemonRestartRequired() bool }
				if errors.As(outcome.err, &restart) && restart.DaemonRestartRequired() {
					return outcome.err
				}
				p.logRecovery(ctx, outcome.err)
				eligible = false
			} else if !outcome.submitted {
				if !continuous {
					return nil
				}
				eligible = false
			} else {
				if !continuous && attempts >= p.config.MaxConcurrent {
					return nil
				}
				needRecovery = true
			}
		}
	}
}
func (p *Producer) logRecovery(ctx context.Context, err error) {
	level := slog.LevelError
	var coder coreplugin.ErrorCoder
	if errors.As(err, &coder) && coder.ErrorCode() == coreplugin.ProtocolCodePluginCrashed {
		level = slog.LevelWarn
	}
	attrs := []any{"error", err}
	var operation *dispatch.SchedulerRecoveryError
	if errors.As(err, &operation) {
		attrs = append(attrs, "method", operation.Method, "provider_namespace", operation.ProviderNamespace, "repo_root", operation.RepoRoot, "reservation_id", operation.ReservationID, "admission_key", operation.AdmissionKey, "run_id", operation.RunID)
	}
	slog.Log(ctx, level, "scheduler pass retained pending recovery", attrs...)
}
