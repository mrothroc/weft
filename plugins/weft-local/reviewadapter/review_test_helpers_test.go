package reviewadapter_test

// parseDesignSections is a test-only alias for the production
// parseDesignSectionsCore helper. Kept for backward compatibility with
// existing designs_review_sideeffects_test.go fixtures that called the
// legacy helper name. These tests now live inside the plugin, so they may
// import plugin packages directly.
func parseDesignSections(content string) map[string]interface{} {
	return parseDesignSectionsCore(content)
}
