package taskcoord

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type nilReporterSource struct{ executor.TaskSource }
type ackReporterSource struct {
	executor.TaskSource
	calls int
}

func (s *ackReporterSource) AckTask(context.Context, string) error { s.calls++; return nil }

// Reflection keeps the RED probe compiling before constructor validation adds
// an error return. The final API and typed error are exercised through that port.
func TestReporterConstructionRefusesAbsentDependencies(t *testing.T) {
	local := &ackReporterSource{}
	for _, tc := range []struct {
		name    string
		adapter *Adapter
		local   executor.TaskSource
	}{
		{"nil-adapter", nil, local}, {"nil-local", &Adapter{}, nil}, {"typed-nil-local", &Adapter{}, (*nilReporterSource)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := tc.local
			result := reflect.ValueOf(NewReporter).Call([]reflect.Value{reflect.ValueOf(tc.adapter), reflect.ValueOf(&source).Elem()})
			if len(result) != 2 || result[1].IsNil() {
				t.Fatal("missing reporter dependency admitted without typed refusal")
			}
			if !result[0].IsNil() {
				t.Fatal("refused construction returned a usable reporter")
			}
			var refusal interface {
				error
				MissingReporterDependency() string
			}
			if err := result[1].Interface().(error); !errors.As(err, &refusal) || refusal.MissingReporterDependency() == "" {
				t.Fatalf("untyped dependency refusal: %v", err)
			}
		})
	}
}
func TestReporterConstructionKeepsAckDelegation(t *testing.T) {
	local := &ackReporterSource{}
	source := executor.TaskSource(local)
	result := reflect.ValueOf(NewReporter).Call([]reflect.Value{reflect.ValueOf(&Adapter{}), reflect.ValueOf(&source).Elem()})
	if len(result) > 1 && !result[1].IsNil() {
		t.Fatal(result[1].Interface())
	}
	reporter := result[0].Interface().(*Reporter)
	if err := reporter.AckTask(t.Context(), "fixture"); err != nil || local.calls != 1 {
		t.Fatalf("ack calls=%d err=%v", local.calls, err)
	}
}
