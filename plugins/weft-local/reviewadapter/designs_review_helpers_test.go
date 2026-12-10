package reviewadapter_test

// Test-only helpers for the design review side-effects tests. An earlier
// refactor moved internal/cli/designs.go's newDesignServiceFromStore here
// because the only surviving caller is designs_review_sideeffects_test.go.
// Keeping it in plugin tests keeps the host shim designs.go core-pure.

import (
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// newDesignServiceFromStore constructs a host DesignService for direct-store
// CLI test paths (no shared App).
//
// TaskStore / StatusLogStore / ReviewResultStore are wired
// opportunistically when the store implements the corresponding
// interface.
func newDesignServiceFromStore(store storage.DesignStore) *services.DesignService {
	opts := []services.DesignServiceOption{}
	if full, ok := store.(storage.Store); ok {
		opts = append(opts, services.WithTaskStore(full))
	}
	if sls, ok := store.(storage.StatusLogStore); ok {
		opts = append(opts, services.WithStatusLogStore(sls))
	}
	if rrs, ok := store.(storage.ReviewResultStore); ok {
		opts = append(opts, services.WithReviewResultStore(rrs))
	}
	return services.NewDesignService(store, opts...)
}
