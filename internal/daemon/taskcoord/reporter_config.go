package taskcoord

import (
	"reflect"

	"wefthq.dev/weft/core/executor"
)

// ReporterConfigurationError refuses incomplete physical reporting composition.
// It grants no execution or fallback reporting permission.
type ReporterConfigurationError struct{ Dependency string }

func (e *ReporterConfigurationError) Error() string {
	return "task coordination reporter requires " + e.Dependency
}
func (e *ReporterConfigurationError) MissingReporterDependency() string { return e.Dependency }

func NewReporter(a *Adapter, local executor.TaskSource) (*Reporter, error) {
	if a == nil {
		return nil, &ReporterConfigurationError{Dependency: "adapter"}
	}
	missing := local == nil
	if !missing {
		switch reflect.ValueOf(local).Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			missing = reflect.ValueOf(local).IsNil()
		}
	}
	if missing {
		return nil, &ReporterConfigurationError{Dependency: "local reporter"}
	}
	return &Reporter{a, local}, nil
}
