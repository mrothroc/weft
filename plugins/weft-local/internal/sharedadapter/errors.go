// Package sharedadapter hosts shared translation helpers used by the
// per-domain shared-handler adapters (sharedtasks, shareddesigns, and
// sharedreleases). It maps plugin model.* storage sentinels onto a
// caller-supplied per-domain shared sentinel set.
//
// This package lives under internal/ rather than sharedhandlers/ because
// it imports plugins/weft-local/internal/model. The sharedhandlers library
// is neutral shared-by-intent code also consumed by external plugins and
// must never import weft-local internal model types.
package sharedadapter

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Sentinels groups the per-domain shared-handler sentinel errors used when
// translating plugin model storage errors.
type Sentinels struct {
	// NotFound is the shared sentinel for model.ErrNotFound.
	NotFound error
	// Conflict is the shared sentinel for model.ErrConflict.
	Conflict error
	// Invalid is the shared sentinel for model.ErrInvalid.
	Invalid error
	// Forbidden is the shared sentinel for model.ErrForbidden.
	Forbidden error
}

// WrapModelErr maps plugin model storage sentinels to caller-supplied shared
// sentinels, preserving the pre-existing adapter message shape:
// fmt.Errorf("%w: %s", sharedSentinel, err.Error()).
//
// That shape flattens the original model error chain to text, so only the
// shared sentinel survives errors.Is on the returned error. Unknown errors and
// matched classes with a nil shared sentinel are returned unchanged.
func WrapModelErr(err error, s Sentinels) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, model.ErrNotFound):
		if s.NotFound == nil {
			return err
		}
		return fmt.Errorf("%w: %s", s.NotFound, err.Error())
	case errors.Is(err, model.ErrConflict):
		if s.Conflict == nil {
			return err
		}
		return fmt.Errorf("%w: %s", s.Conflict, err.Error())
	case errors.Is(err, model.ErrInvalid):
		if s.Invalid == nil {
			return err
		}
		return fmt.Errorf("%w: %s", s.Invalid, err.Error())
	case errors.Is(err, model.ErrForbidden):
		if s.Forbidden == nil {
			return err
		}
		return fmt.Errorf("%w: %s", s.Forbidden, err.Error())
	default:
		return err
	}
}
