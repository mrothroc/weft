package dispatch

import (
	"errors"
	"time"
)

const (
	DefaultAdhocLeaseTTL       = 30 * time.Second
	DefaultAdhocRenewalCadence = 10 * time.Second
)

// AdhocLeaseTiming configures host-owned ad hoc authority. Pool timing belongs
// to its provider. A nil AdhocDeps.LeaseTiming selects the defaults; an explicit
// value must supply both durations.
type AdhocLeaseTiming struct {
	TTL            time.Duration
	RenewalCadence time.Duration
}

// ResolveAdhocLeaseTiming defaults absent timing and refuses invalid overrides.
func ResolveAdhocLeaseTiming(timing *AdhocLeaseTiming) (AdhocLeaseTiming, error) {
	resolved := AdhocLeaseTiming{TTL: DefaultAdhocLeaseTTL, RenewalCadence: DefaultAdhocRenewalCadence}
	if timing != nil {
		resolved = *timing
	}
	if resolved.TTL <= 0 {
		return AdhocLeaseTiming{}, errors.New("ad hoc lease TTL must be positive")
	}
	if resolved.RenewalCadence <= 0 {
		return AdhocLeaseTiming{}, errors.New("ad hoc renewal cadence must be positive")
	}
	if resolved.RenewalCadence >= resolved.TTL {
		return AdhocLeaseTiming{}, errors.New("ad hoc renewal cadence must be less than TTL")
	}
	return resolved, nil
}
