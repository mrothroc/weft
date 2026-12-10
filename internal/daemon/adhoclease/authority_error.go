package adhoclease

import (
	"context"
	"database/sql"
	"errors"
)

const maxStoreErrorNodes = 256

type storeFailureClass struct {
	kind, category string
	pureMissing    bool
}

// storeFailureContext freezes the operation's context outcome, not its context.
// A later cancellation in an outer caller cannot turn an internal deadline into
// caller cancellation. The complete child tree is still inspected.
type storeFailureContext struct {
	err, outcome error
}

func (e *storeFailureContext) Error() string { return e.err.Error() }
func (e *storeFailureContext) Unwrap() error { return e.err }

func captureStoreFailure(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	return &storeFailureContext{err: err, outcome: ctx.Err()}
}

func classifyStoreFailure(ctx context.Context, err error) storeFailureClass {
	var visited int
	var hard, missing, exhausted bool
	var rank int
	var walk func(error, error)
	walk = func(cause, outcome error) {
		if exhausted {
			return
		}
		if visited == maxStoreErrorNodes {
			exhausted = true
			return
		}
		visited++
		if cause == nil {
			return
		}
		if captured, ok := cause.(*storeFailureContext); ok {
			walk(captured.err, captured.outcome)
			return
		}
		leafKnown := false
		switch cause {
		case sql.ErrNoRows:
			missing, leafKnown = true, true
		case context.DeadlineExceeded:
			leafKnown = true
			if outcome == context.DeadlineExceeded {
				rank = max(rank, 3)
			} else {
				hard = true
			}
		case context.Canceled:
			leafKnown = true
			if outcome == context.Canceled {
				rank = max(rank, 2)
			} else {
				hard = true
			}
		}
		if _, ok := cause.(*authorityRecoveryError); ok {
			hard, leafKnown = true, true
		}
		if _, ok := cause.(*issuerRecoveryStateError); ok {
			hard, leafKnown = true, true
		}
		if coded, ok := cause.(interface{ Code() int }); ok {
			leafKnown = true
			if code := coded.Code() & 255; code == 5 || code == 6 {
				rank = max(rank, 1)
			} else {
				hard = true
			}
		}
		switch wrapped := cause.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 && !leafKnown {
				hard = true
			}
			for _, child := range children {
				walk(child, outcome)
				if exhausted {
					break
				}
			}
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child == nil && !leafKnown {
				hard = true
			}
			walk(child, outcome)
		default:
			if !leafKnown {
				hard = true
			}
		}
	}
	walk(err, ctx.Err())
	if exhausted {
		return storeFailureClass{kind: "hard"}
	}
	// Keep renewal's definite missing-row precedence, even in a joined tree.
	if missing {
		return storeFailureClass{kind: "missing", pureMissing: !hard && rank == 0}
	}
	if hard || rank == 0 {
		return storeFailureClass{kind: "hard"}
	}
	category := "store_busy"
	switch rank {
	case 3:
		category = "deadline_exceeded"
	case 2:
		category = "context_canceled"
	}
	return storeFailureClass{kind: "transient", category: category}
}

func continuityReadFailure(ctx context.Context, err error) error {
	err = captureStoreFailure(ctx, err)
	if err == nil || classifyStoreFailure(ctx, err).kind == "transient" {
		return err
	}
	return errors.Join(continuityFailure(), err)
}

// Compatibility absence must not discard a different joined cause. Use the same
// complete bounded classification, including singleton/missing-only joins.
func pureMissingRow(err error) bool {
	return err != nil && classifyStoreFailure(context.Background(), err).pureMissing
}
