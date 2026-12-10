package pluginserver

import (
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
)

// Enumerate the exported method set so future methods on each task error type
// are exercised automatically, including promoted methods.
func TestRenewalErrorNilReceiverMethods(t *testing.T) {
	t.Parallel()
	types := []reflect.Type{reflect.TypeOf((*workerProtocolCause)(nil))}
	for _, typ := range types {
		if typ.NumMethod() == 0 {
			t.Fatalf("empty method set for %s", typ)
		}
		for index := 0; index < typ.NumMethod(); index++ {
			method := typ.Method(index)
			t.Run(typ.Elem().Name()+"/"+method.Name, func(t *testing.T) {
				defer func() {
					if panicValue := recover(); panicValue != nil {
						t.Errorf("%s.%s panicked on nil receiver: %v", typ, method.Name, panicValue)
					}
				}()
				arguments := make([]reflect.Value, method.Type.NumIn())
				for n := range arguments {
					arguments[n] = reflect.Zero(method.Type.In(n))
				}
				output := method.Func.Call(arguments)
				if method.Name == "Is" && len(output) == 1 && output[0].Kind() == reflect.Bool {
					if output[0].Bool() {
						t.Error("nil receiver claimed a zero-argument match")
					}
					if len(arguments) == 2 && method.Type.In(1) == reflect.TypeFor[error]() {
						arguments[1] = reflect.ValueOf(executor.ErrLeaseLost)
						if method.Func.Call(arguments)[0].Bool() {
							t.Error("nil receiver claimed lease loss")
						}
					}
				}
			})
		}
	}
}
