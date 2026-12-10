//go:build darwin

package procidentity

import (
	"reflect"
	"testing"
)

func TestNativeCensusDiagnosticAdapter(t *testing.T) {
	if _, ok := reflect.TypeOf(ExecutionProbe{}).MethodByName("CensusWithDiagnostics"); !ok {
		t.Fatal("native adapter missing optional CensusWithDiagnostics method")
	}
}
