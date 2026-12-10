package weftlocal

import "reflect"

// RegisteredParameterTypes returns the concrete decode types without opening a
// store. Schema generation uses the same registrations as production dispatch.
func RegisteredParameterTypes() map[string]reflect.Type {
	p := &Plugin{handlers: map[string]HandlerFunc{}}
	registerAllHandlers(p)
	return p.DecodeParamTypes()
}
