package entityservice

import (
	"fmt"

	"wefthq.dev/weft/core/entity"
)

// ErrProviderUnavailable indicates no Provider is registered for the
// requested Kind. It wraps entity.ErrServiceUnavailable so callers that
// only care about "is the operation servable?" can match the broader
// sentinel; callers that want to distinguish "provider missing" from
// "provider lacks capability" can match this narrower one.
//
// The facade returns errors satisfying ErrProviderUnavailable ONLY for
// the missing-Provider case. When a Provider exists but its Capabilities
// for the Kind do not advertise the op, the facade returns an error
// wrapping entity.ErrServiceUnavailable WITHOUT wrapping
// ErrProviderUnavailable.
//
// Matching:
//
//	errors.Is(err, entityservice.ErrProviderUnavailable) // narrow
//	errors.Is(err, entity.ErrServiceUnavailable)         // broad
//
// Both match for the missing-Provider case. Only the broad one matches
// for the capability-unavailable case.
//
// This sentinel is a package-local wrapper of entity.ErrServiceUnavailable
// (itself a re-export of core/apperrors.ErrServiceUnavailable). It is
// NOT a new sentinel in core/apperrors; per the rule in
// core/entity/errors.go ("Do not fork the error vocabulary") the canonical
// sentinels are not extended for this distinction.
var ErrProviderUnavailable = fmt.Errorf("entityservice: provider unavailable: %w", entity.ErrServiceUnavailable)
