package reconciliation

import (
	"context"
	"errors"
	"reflect"
	"time"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/reconcile/daemon"
	"wefthq.dev/weft/internal/process"
)

// Inquiry is scoped to one authorized route and one command invocation.
type Inquiry struct {
	daemon.Route
	Owner            string
	RuntimeSupported bool
	Source           Source
	Resolver         *process.ProcessResolver
	snapshot         reconcile.Snapshot
}

func (q *Inquiry) Snapshot(ctx context.Context, ref entity.Ref) (reconcile.Snapshot, error) {
	s, err := q.Route.Snapshot(ctx, ref)
	q.snapshot = s
	return s, err
}

func (q Inquiry) Run(ctx context.Context, req reconcile.Request) (*reconcile.Report, error) {
	return q.Observe(ctx, req)
}

func (q *Inquiry) Observe(ctx context.Context, req reconcile.Request) (*reconcile.Report, error) {
	report, err := reconcile.Run(ctx, req, q)
	if err != nil {
		return nil, err
	}
	items, err := q.runtimeItems(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var fatal *reconcile.Refusal
		if errors.As(err, &fatal) {
			return nil, err
		}
		items = []reconcile.Item{finding(daemonproto.RunExpectation{}, unknown)}
	}
	report.Items = append(report.Items, items...)
	return report, nil
}

func (q Inquiry) runtimeItems(ctx context.Context) ([]reconcile.Item, error) {
	unavailable := errors.New(unknown)
	if !q.RuntimeSupported {
		return nil, unavailable
	}
	child, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	before, err := q.Route.Runtime(child, q.snapshot.Identity)
	if err != nil {
		return nil, err
	}
	mismatch := &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the entity and workflow"}
	if before.Applicability == "runs" && before.Owner != q.Owner {
		return nil, mismatch
	}
	if before.ProcessOrigin == "dispatch" {
		if q.Resolver == nil {
			return nil, mismatch
		}
		p, e := q.Resolver.Resolve(q.snapshot.ProcessName)
		if e != nil || p.Definition.Name != q.snapshot.ProcessName || string(p.RawYAML) != q.snapshot.ProcessYAML {
			return nil, mismatch
		}
	}
	if before.Applicability == "unavailable" {
		return nil, unavailable
	}
	items := q.Source.inspect(child, before)
	after, err := q.Route.Runtime(child, q.snapshot.Identity)
	if err != nil {
		return nil, err
	}
	if before.ProcessOrigin != after.ProcessOrigin || before.Applicability == "runs" && after.Applicability == "runs" && (before.Owner != after.Owner || before.Store != after.Store || before.Subject != after.Subject) {
		return nil, mismatch
	}
	if child.Err() != nil || !reflect.DeepEqual(before, after) {
		return nil, unavailable
	}
	return items, nil
}
