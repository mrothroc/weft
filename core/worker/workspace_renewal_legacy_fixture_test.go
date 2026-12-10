package worker

import (
	"context"
	"wefthq.dev/weft/core/executor"
)

type observedLeaseRenewer struct {
	TaskLeaser
	renewer  LeaseRenewer
	observer *leaseRenewalObserver
}

func (r observedLeaseRenewer) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	reply, err := r.renewer.RenewLease(ctx, ref)
	validity := reply.ExpiresAt.Sub(reply.ServerTime)
	if err == nil && ctx.Err() == nil && ref.Token != "" && ref.Generation != "" && reply.Lease == ref && !reply.ServerTime.IsZero() && !reply.ExpiresAt.IsZero() && validity > 0 && reply.ServerTime.Add(validity).Equal(reply.ExpiresAt) {
		if err := r.observer.record(reply); err != nil {
			logWorkspaceRenewalWriteFailure(ref, err)
		}
	}
	return reply, err
}

type observedDecliningLeaser struct {
	TaskLeaser
	LeaseDecliner
}
type observedDecliningRenewer struct {
	observedLeaseRenewer
	LeaseDecliner
}

// Method sets preserve absence as well as presence. Reporter and lifecycle
// dependencies remain the original objects; neither is wrapped here.
func observeLeaseRenewals(original TaskLeaser, observer *leaseRenewalObserver) TaskLeaser {
	wrapped := observeLeaseRenewalMethods(original, observer)
	resolver, ok := original.(RunBindingResolver)
	if !ok {
		return wrapped
	}
	switch value := wrapped.(type) {
	case observedDecliningRenewer:
		return observedResolvingDecliningRenewer{value, resolver}
	case observedLeaseRenewer:
		return observedResolvingRenewer{value, resolver}
	case observedDecliningLeaser:
		return observedResolvingDecliner{value, resolver}
	default:
		return wrapped
	}
}

type observedResolvingRenewer struct {
	observedLeaseRenewer
	RunBindingResolver
}
type observedResolvingDecliningRenewer struct {
	observedDecliningRenewer
	RunBindingResolver
}
type observedResolvingDecliner struct {
	observedDecliningLeaser
	RunBindingResolver
}

func observeLeaseRenewalMethods(original TaskLeaser, observer *leaseRenewalObserver) TaskLeaser {
	renewer, renew := original.(LeaseRenewer)
	decliner, decline := original.(LeaseDecliner)
	if renew {
		wrapped := observedLeaseRenewer{TaskLeaser: original, renewer: renewer, observer: observer}
		if decline {
			return observedDecliningRenewer{wrapped, decliner}
		}
		return wrapped
	}
	if decline {
		return observedDecliningLeaser{original, decliner}
	}
	return original
}
