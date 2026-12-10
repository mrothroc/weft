package weftlocal

import (
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
)

// NewSDLCPrerequisitePolicy is the public constructor for the SDLC
// PrerequisitePolicy implementation. It exists at
// the plugin's public package surface so the host app (internal/app) can
// wire it without reaching into the plugin's internal/ tree — Go's internal
// visibility rules prevent that direct import.
//
// The returned value satisfies serviceapi.PrerequisitePolicy; callers pass
// it to service.WithPrerequisitePolicy when constructing a TaskService.
func NewSDLCPrerequisitePolicy() serviceapi.PrerequisitePolicy {
	return pluginservice.NewSDLCPrerequisitePolicy()
}
