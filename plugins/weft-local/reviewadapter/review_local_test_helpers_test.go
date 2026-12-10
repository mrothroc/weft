package reviewadapter_test

// review_local_test_helpers_test.go holds the TEST-ONLY local design-review
// adapters that used to live in the production review_local.go. An earlier
// proxy-routing change removed the last production
// callers: `weft releases review-train` now routes through the plugin proxy
// (releases action=review_train) and `weft designs review` already routes
// through the proxy, so these helpers only back plugin reviewadapter tests.
// Keeping them in the plugin test package preserves the existing
// design-review coverage without reintroducing plugin imports to host
// production code.

import "wefthq.dev/weft/plugins/weft-local/reviewadapter"

// parseDesignSectionsCore is the test-side wrapper around the shared
// design-content parser, driving the local design review without importing
// the local design gate package from production code.
func parseDesignSectionsCore(content string) map[string]interface{} {
	return reviewadapter.ParseDesignSections(content)
}
