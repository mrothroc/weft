// Package weftlocal_test contains R3 B5's single-file contract lock for every
// wire-shape alias chain created by R3 B1/B2/B3.
//
// Per-package alias tests from B2 live next to each alias and can be deleted or
// updated in the same change that de-aliases a type; this file lives in a
// different package so a future de-aliasing of any link breaks loudly here. It
// asserts type identity through reflect.TypeOf equality of aliases, not
// field-shape equality, because aliases guarantee byte-identical wire output.
//
// Companion coverage lives in the package-local golden JSON and import-guard
// tests under plugins/weft-local/sourcefile and plugins/weft-local/provenance
// (B2); ProtocolError Details JSON round-trip coverage in
// core/plugin/transport/envelope_test.go (TestEnvelopeRoundTrip_ProtocolError)
// and bridge survival in pluginserver/bridge_error_test.go (B1); aggregation
// invariants in core/gate/runner_test.go (TestRunResult_Merge) and
// core/transition/runner_test.go (TestRun_EquivalenceWithGateRunner) (B3).
package weftlocal_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	transport "wefthq.dev/weft/core/plugin/transport"
	process "wefthq.dev/weft/core/process"
	coreresult "wefthq.dev/weft/core/result"
	coretransition "wefthq.dev/weft/core/transition"
	hostplugin "wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	embeddedstorage "wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	reviewadapter "wefthq.dev/weft/plugins/weft-local/reviewadapter"
	codereviewwire "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire"
	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

var (
	_ func(context.Context, *process.ProcessDefinition, string, string, coregate.StageOutput, map[string]coretransition.GateFunc) (coregate.RunResult, error) = coretransition.Run
	_ func(context.Context, coregate.StageOutput) (coregate.GateResult, error)                                                                                = (coretransition.GateFunc)(nil)
)

func TestProtocolErrorAliasChain(t *testing.T) {
	want := reflect.TypeOf(transport.ProtocolError{})
	assertSameType(t, "weftlocal.ProtocolError", reflect.TypeOf(weftlocal.ProtocolError{}), want)
	assertSameType(t, "coreplugin.ProtocolError", reflect.TypeOf(coreplugin.ProtocolError{}), want)
	assertSameType(t, "hostplugin.ProtocolError", reflect.TypeOf(hostplugin.ProtocolError{}), want)
	assertSameType(t, "embeddedstorage.ProtocolError", reflect.TypeOf(embeddedstorage.ProtocolError{}), want)
}

func TestProtocolErrorGoldenWireBytes(t *testing.T) {
	withDetails, err := json.Marshal(transport.ProtocolError{
		Code:    "BAD_INPUT",
		Message: "invalid payload",
		Details: map[string]any{"field": "value"},
	})
	if err != nil {
		t.Fatalf("Marshal(ProtocolError with Details): %v", err)
	}
	const wantWithDetails = `{"code":"BAD_INPUT","message":"invalid payload","details":{"field":"value"}}`
	if string(withDetails) != wantWithDetails {
		t.Fatalf("Marshal(ProtocolError with Details) = %s, want %s", withDetails, wantWithDetails)
	}

	withoutDetails, err := json.Marshal(transport.ProtocolError{
		Code:    "BAD_INPUT",
		Message: "invalid payload",
	})
	if err != nil {
		t.Fatalf("Marshal(ProtocolError without Details): %v", err)
	}
	const wantWithoutDetails = `{"code":"BAD_INPUT","message":"invalid payload"}`
	if string(withoutDetails) != wantWithoutDetails {
		t.Fatalf("Marshal(ProtocolError without Details) = %s, want %s", withoutDetails, wantWithoutDetails)
	}
}

func TestViolationTypeIdentity(t *testing.T) {
	assertSameType(t, "coregate.Violation", reflect.TypeOf(coregate.Violation{}), reflect.TypeOf(coreresult.Violation{}))

	got, err := json.Marshal(coregate.Violation{
		Type:        "a",
		Description: "b",
		Severity:    "c",
	})
	if err != nil {
		t.Fatalf("Marshal(coregate.Violation): %v", err)
	}
	const want = `{"type":"a","description":"b","severity":"c"}`
	if string(got) != want {
		t.Fatalf("Marshal(coregate.Violation) = %s, want %s", got, want)
	}
}

func TestCodeFileAliasChain(t *testing.T) {
	want := reflect.TypeOf(sourcefile.File{})
	assertSameType(t, "codegate.CodeFile", reflect.TypeOf(codegate.CodeFile{}), want)
	assertSameType(t, "reviewadapter.CodeFile", reflect.TypeOf(reviewadapter.CodeFile{}), want)
	assertSameType(t, "codereviewwire.File", reflect.TypeOf(codereviewwire.File{}), want)
}

func assertSameType(t *testing.T, name string, got, want reflect.Type) {
	t.Helper()
	if got != want {
		t.Fatalf("%s type = %v, want %v", name, got, want)
	}
}
