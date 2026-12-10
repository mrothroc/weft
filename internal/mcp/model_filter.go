package mcp

import (
	"context"
	"path/filepath"
)

// FilteredModelCatalog wraps an AvailableModelLister and removes models
// matching any of the configured block patterns (glob syntax).
type FilteredModelCatalog struct {
	inner    AvailableModelLister
	patterns []string
}

// NewFilteredModelCatalog creates a catalog that filters out models matching
// any of the given glob patterns. An empty pattern list passes all models
// through unchanged.
func NewFilteredModelCatalog(inner AvailableModelLister, blockedPatterns []string) *FilteredModelCatalog {
	return &FilteredModelCatalog{inner: inner, patterns: blockedPatterns}
}

// ListModels returns the inner catalog's models with blocked patterns removed.
func (f *FilteredModelCatalog) ListModels(ctx context.Context) ([]AvailableModel, error) {
	models, err := f.inner.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	if len(f.patterns) == 0 {
		return models, nil
	}

	filtered := make([]AvailableModel, 0, len(models))
	for _, m := range models {
		if !f.isBlocked(m.Name) {
			filtered = append(filtered, m)
		}
	}
	return filtered, nil
}

func (f *FilteredModelCatalog) isBlocked(name string) bool {
	for _, pattern := range f.patterns {
		if matched, _ := filepath.Match(pattern, name); matched {
			return true
		}
	}
	return false
}
