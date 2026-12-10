package weftlocal

import (
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/entityservice"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// NewEntityProviderFromStore returns the plugin-owned neutral entity provider
// wired directly over the plugin storage interfaces.
func NewEntityProviderFromStore(store storage.Store) entity.Provider {
	return entityservice.NewProviderFromStore(store)
}
