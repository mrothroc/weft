package runtimepath

import (
	"strings"
	"testing"
)

func TestRuntimeEnvironmentGuardControls(t *testing.T) {
	for _, source := range []string{
		`package p; import "os"; var value=os.Getenv("WEFT_RUNTIME_DIR")`,
		`package p; import r "wefthq.dev/weft/internal/worker/runtimepath"; var value=r.Capture`,
		`package p; import "os"; var lookup=os.Getenv; func f(){_=lookup("WEFT_RUNTIME_DIR")}`,
		`package p; import r "wefthq.dev/weft/internal/worker/runtimepath"; func f(){ get:=r.Capture; _=get() }`,
		`package p; import r "wefthq.dev/weft/internal/worker/runtimepath"; func f(){ _=r.Current() }`,
		`package p; import "os"; const key="WEFT_"+"RUNTIME_DIR"; func f(){ _=os.Getenv(key) }`,
		`package p; import "os"; func f(){ _ = os.Getenv("WEFT_RUNTIME_DIR") }`,
		`package p; import operating "os"; func f(){ _ = operating.LookupEnv("WEFT_ADHOC_AUTHORITY_ROOT") }`,
		`package p; import "os"; func f(){ const key = "WEFT_RUNTIME_DIR"; _ = os.Getenv(key) }`,
		`package p; import "os"; func f(){ lookup := os.Getenv; _ = lookup("WEFT_RUNTIME_DIR") }`,
		`package p; import "wefthq.dev/weft/internal/worker/runtimepath"; func f(){ _ = runtimepath.Capture() }`,
	} {
		findings, err := scanRuntimeEnvironmentSource("internal/example/deep.go", []byte(source))
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) == 0 {
			t.Errorf("missed deep environment read: %s", source)
		}
	}
	repeatedLegacy := `package r; import p "wefthq.dev/weft/internal/worker/runtimepath"; func New(){_=p.Current();_=p.Current()}`
	legacyFindings, legacyErr := scanRuntimeEnvironmentSource("internal/worker/runtimeregistry/runtimeregistry.go", []byte(repeatedLegacy))
	if legacyErr != nil || len(legacyFindings) == 0 {
		t.Fatalf("deferred reader exemption expanded: %v %v", legacyFindings, legacyErr)
	}
	repeated := `package cli; import r "wefthq.dev/weft/internal/worker/runtimepath"; func Execute(){_=r.Capture();_=r.Capture()}`
	findings, err := scanRuntimeEnvironmentSource("internal/cli/root.go", []byte(repeated))
	if err != nil || len(findings) == 0 {
		t.Fatalf("root capture cardinality was not enforced: %v %v", findings, err)
	}

	for _, source := range []string{
		`package p; import "os"; func f(){ _ = os.Getenv("UNRELATED_OPTION") }`,
		`package p; func f(){ _ = inputs.Layout() }`,
	} {
		findings, err := scanRuntimeEnvironmentSource("internal/example/deep.go", []byte(source))
		if err != nil || len(findings) != 0 {
			t.Fatalf("valid explicit input: %v %v", findings, err)
		}
	}
}

func TestMaintenanceRuntimeCaptureGuardControls(t *testing.T) {
	for _, source := range []string{
		`package maintenance;import "os";func deep(){_=os.Getenv("WEFT_RUNTIME_DIR")}`,
		`package maintenance;import r "wefthq.dev/weft/internal/worker/runtimepath";func deep(){_=r.Current()}`,
		`package maintenance;import r "wefthq.dev/weft/internal/worker/runtimepath";func deep(){_=r.Capture()}`,
	} {
		findings, err := scanRuntimeEnvironmentSource("internal/daemon/maintenance/cohort_host.go", []byte(source))
		if err != nil || len(findings) == 0 {
			t.Fatalf("unguarded maintenance reader: %v %v", findings, err)
		}
	}
	source := `package maintenance;import r "wefthq.dev/weft/internal/worker/runtimepath";func hostRegistry(){_=r.Current(inputs...)}`
	findings, err := scanRuntimeEnvironmentSource("internal/daemon/maintenance/cohort_host.go", []byte(source))
	if err != nil || len(findings) != 0 {
		t.Fatalf("explicit owner refused: %v %v", findings, err)
	}
}

func TestAuthPassthroughGuardControls(t *testing.T) {
	for _, source := range []string{
		`package cli; import o "os"; func newAuthExecCommand(){_=o.Environ()}`,
		`package cli; import o "os"; var inherited=o.Environ; func newAuthExecCommand(){_=inherited()}`,
		`package cli; import o "os"; var lookup=o.LookupEnv; func newAuthExecCommand(){_=lookup("WEFT_TASK_TOKEN")}`,
		`package cli; import o "os"; func newAuthExecCommand(){_=o.LookupEnv("WEFT_TASK_TOKEN")}`,
		`package cli; import r "wefthq.dev/weft/internal/worker/runtimepath"; var cached=r.CaptureProcess()`,
	} {
		filename := "internal/cli/auth_exec.go"
		if strings.Contains(source, "var cached") {
			filename = "internal/cli/runtime_inputs.go"
		}
		findings, err := scanRuntimeEnvironmentSource(filename, []byte(source))
		if err != nil || len(findings) == 0 {
			t.Fatalf("unguarded invocation inputs: %v %v", findings, err)
		}
	}
}
