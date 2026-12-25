package executor

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

type terminalPhaseKey struct{}
type terminalLoggerKey struct{}
type terminalWriteKey struct{}

// WithTerminalTimingLogger scopes terminal diagnostics to the invocation.
func WithTerminalTimingLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, terminalLoggerKey{}, logger)
}

type terminalPhase struct {
	start, deadline time.Time
	logger          *slog.Logger
	mu              sync.Mutex
	writes          []*terminalWrite
	finished        bool
}

type terminalWrite struct {
	op                   string
	start, end           time.Time
	remaining, transport time.Duration
	outcome              string
}

// RecordTerminalTransport records the transport portion of a synchronous write.
func RecordTerminalTransport(ctx context.Context, d time.Duration) {
	if w, ok := ctx.Value(terminalWriteKey{}).(*terminalWrite); ok {
		p := phaseFrom(ctx)
		p.mu.Lock()
		w.transport += d
		p.mu.Unlock()
	}
}

func phaseFrom(ctx context.Context) *terminalPhase {
	p, _ := ctx.Value(terminalPhaseKey{}).(*terminalPhase)
	return p
}

// TerminalPreparationDeadline identifies a scheduled workflow completion and
// limits the renewal join independently of the outer delivery window.
func TerminalPreparationDeadline(ctx context.Context) (time.Time, bool) {
	p := phaseFrom(ctx)
	if p == nil {
		return time.Time{}, false
	}
	return earlierTerminal(p.start.Add(TerminalDrainBudget), p.deadline), true
}

func earlierTerminal(a, b time.Time) time.Time {
	if !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func (f *RunFinalizer) preparationWindow(ctx context.Context, r Finalization) context.Context {
	if r.Payload.Kind != TerminalReportComplete || r.Entry == nil || r.Progress == nil {
		return ctx
	}
	// Anchor all three allowances before draining output. Neither admission
	// nor a later notification is allowed to move this deadline forward.
	now := time.Now()
	deadline := now.Add(3 * TerminalDrainBudget)
	for _, c := range []context.Context{ctx, f.origin} {
		if d, ok := c.Deadline(); ok {
			deadline = earlierTerminal(deadline, d)
		}
	}
	if owner, ok := f.config.Admission.(interface{ TerminalAuthorityDeadline() time.Time }); ok {
		deadline = earlierTerminal(deadline, owner.TerminalAuthorityDeadline())
	}
	logger, _ := ctx.Value(terminalLoggerKey{}).(*slog.Logger)
	if logger == nil {
		logger = slog.Default()
	}
	p := &terminalPhase{start: now, deadline: deadline, logger: logger.With("run_id", f.config.Lease.Run.RunID, "attempt", f.config.Lease.Run.Attempt)}
	return context.WithValue(ctx, terminalPhaseKey{}, p)
}

func terminalCall(ctx context.Context, op string) (context.Context, func(error)) {
	p := phaseFrom(ctx)
	if p == nil {
		return ctx, func(error) {}
	}
	now := time.Now()
	d := now.Add(TerminalDrainBudget)
	switch op {
	case "state":
		d = p.start.Add(TerminalDrainBudget)
	case "progress":
		d = earlierTerminal(d, p.start.Add(2*TerminalDrainBudget))
	}
	if limit, ok := ctx.Deadline(); ok {
		d = earlierTerminal(d, limit)
	}
	child, cancel := context.WithDeadline(ctx, d)
	w := &terminalWrite{op: op, start: now, remaining: d.Sub(now)}
	return context.WithValue(child, terminalWriteKey{}, w), func(err error) {
		end := time.Now()
		cancel()
		outcome := terminalTimingOutcome(err)
		p.mu.Lock()
		w.outcome, w.end = outcome, end
		p.writes = append(p.writes, w)
		p.mu.Unlock()
	}
}

func terminalTimingOutcome(err error) string {
	var progress *ProgressReportError
	switch {
	case err == nil:
		return "accepted"
	case errors.As(err, &progress) && (progress.Outcome == ProgressReportRefused || progress.Outcome == ProgressReportUnavailable):
		return progress.Outcome
	case errors.Is(err, ErrLeaseLost):
		return "lease_lost"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case TerminalReportWasUnsubmitted(err):
		return "unsubmitted"
	default:
		return "unconfirmed"
	}
}

func (p *terminalPhase) finish(err error) {
	if p == nil {
		return
	}
	end := time.Now()
	p.mu.Lock()
	if p.finished {
		p.mu.Unlock()
		return
	}
	p.finished = true
	writes := make([]terminalWrite, len(p.writes))
	for i, w := range p.writes {
		writes[i] = *w
	}
	p.mu.Unlock()
	setup := end.Sub(p.start)
	for i, w := range writes {
		fields := []any{"operation", w.op, "ordinal", i + 1, "duration_us", w.end.Sub(w.start).Microseconds(), "outcome", w.outcome, "remaining_us", w.remaining.Microseconds()}
		if i == 0 {
			setup = w.start.Sub(p.start)
		} else {
			fields = append(fields, "gap_us", w.start.Sub(writes[i-1].end).Microseconds())
		}
		if w.transport > 0 {
			fields = append(fields, "transport_us", w.transport.Microseconds())
		}
		p.logger.Info("terminal write", fields...)
	}
	p.logger.Info("terminal phase", "elapsed_us", end.Sub(p.start).Microseconds(), "setup_us", setup.Microseconds(), "writes", len(writes), "outcome", terminalTimingOutcome(err))
}

func (f *RunFinalizer) stopPhase(err error) {
	f.mu.Lock()
	ctx, cancel := f.reportCtx, f.cancel
	f.mu.Unlock()
	if ctx != nil && phaseFrom(ctx) != nil {
		cancel()
		phaseFrom(ctx).finish(err)
	}
}

func terminalContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := ctx.Deadline(); ok && phaseFrom(ctx) != nil && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	return nil
}
