//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"runtime/debug"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// divergentCoreReport builds the automatic diagnostic assessment for a fixture
// plugin whose embedded core module differs from the host's. The comparison is
// the real plugincheck assessor; only the build metadata is injected.
func divergentCoreReport(name string) pluginCheckReport {
	host := &debug.BuildInfo{
		Main: debug.Module{Path: "wefthq.dev/weft", Version: "v9.2.0"},
		Deps: []*debug.Module{{Path: "wefthq.dev/weft/core", Version: "v9.2.0"}},
	}
	built := &debug.BuildInfo{
		Main: debug.Module{Path: "example.test/fixture-plugin", Version: "v1.0.0"},
		Deps: []*debug.Module{{Path: "wefthq.dev/weft/core", Version: "v9.0.0"}},
	}
	a := plugincheck.Compare(host, built)
	e := pluginCheckEntry{Name: name, Source: plugin.SourceUser, Binary: "/fixture/probe", Assessment: a}
	e.Remedy = pluginBuildRemedy(e)
	return pluginCheckReport{Outcome: a.Outcome, ExitCode: 1, Plugins: []pluginCheckEntry{e}}
}

// TestAdhocStrictRefusalDiagnosticShowsCoreDivergence drives an ad hoc dispatch
// whose fixture provider refuses a newer wire field with
// INVALID_PARAMS/adhoc_reference_invalid, then asserts the automatic
// build-version diagnostic reports the differing core module on stderr without
// changing the outcome or exit code. The environment opt-out still wins.
func TestAdhocStrictRefusalDiagnosticShowsCoreDivergence(t *testing.T) {
	root, _, _, a, deps := cliWorkflowFixture(t)
	scope := daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
	provider := adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		if p.Operation.Kind == "reserve" {
			return "reserved", nil
		}
		return "active", nil
	})
	a.TaskOwner = "fixture"
	a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return s.ReferenceBootstrap(ctx, a.TaskOwner)
	}
	// The provider's strict decoder refuses the new wire field after the binding
	// exists, which is the real recovery path that retains the task binding.
	a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocApply {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		return provider.Call(ctx, method, raw)
	}
	policy := clifixture.DiagnosticPolicy{}
	deps.DispatchDeps = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	deps.WorkflowStartStateResolver = policy
	setDispatchParityCLI(t, mcp.NewDaemonToolWithDeps(nil, deps))

	var out bytes.Buffer
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetArgs([]string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", root})
	err := tasksDispatchCmd.Execute()
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Code != 7 {
		t.Fatalf("dispatch err=%v output=%s", err, &out)
	}
	// The refusal reaches the diagnostic carrying both its kind and its owner.
	var recovery *taskcoord.TaskBindingRecoveryError
	if !errors.As(err, &recovery) || recovery.PluginOwner() != "fixture" {
		t.Fatalf("recovery error lost owner: %v", err)
	}
	if pe := recovery.PublicAdhocError(); pe == nil || pe.ErrorKind() != "adhoc_reference_invalid" {
		t.Fatalf("recovery error lost refusal kind: %+v", pe)
	}
	// The original failure text, stdout line and classification are authoritative.
	baselineOutcome, baselineCode := classifyDispatch(dispatch.DispatchOutcome{}, err)
	baselineText := err.Error()
	baselineStdout := out.String()
	if !strings.Contains(baselineText, "requires receipt recovery") {
		t.Fatalf("unexpected dispatch error text: %s", baselineText)
	}
	if exit.Outcome != "recovery_required" || !strings.Contains(baselineStdout, "outcome=recovery_required exit_code=7") {
		t.Fatalf("unexpected recovery outcome: %s\n%s", exit.Outcome, baselineStdout)
	}

	var stderr bytes.Buffer
	inspections := 0
	emitPluginFailureDiagnosticsWith(&stderr, err, false, func(name string) pluginCheckReport {
		inspections++
		if name != "fixture" {
			t.Fatalf("inspect name = %q; want fixture", name)
		}
		return divergentCoreReport(name)
	})
	if inspections != 1 {
		t.Fatalf("build inspections = %d; want 1; stderr=%s", inspections, &stderr)
	}
	if !strings.Contains(stderr.String(), "module=wefthq.dev/weft/core host=v9.2.0 plugin=v9.0.0") {
		t.Fatalf("stderr missing core divergence row:\n%s", &stderr)
	}
	if gotOutcome, gotCode := classifyDispatch(dispatch.DispatchOutcome{}, err); gotOutcome != baselineOutcome || gotCode != baselineCode || err.Error() != baselineText {
		t.Fatalf("diagnostic changed the failure: %s/%d %q -> %s/%d %q", baselineOutcome, baselineCode, baselineText, gotOutcome, gotCode, err.Error())
	}
	if out.String() != baselineStdout {
		t.Fatalf("diagnostic changed the outcome line: %q -> %q", baselineStdout, out.String())
	}

	// The explicit opt-out still suppresses the automatic diagnostic and scan.
	t.Setenv(plugincheck.DisableDiagnostics, "1")
	var suppressed bytes.Buffer
	emitPluginFailureDiagnosticsWith(&suppressed, err, false, func(string) pluginCheckReport {
		t.Fatal("override performed scan")
		return pluginCheckReport{}
	})
	if strings.Contains(suppressed.String(), "module=wefthq.dev/weft/core") || strings.Contains(suppressed.String(), "outcome=DIVERGED") {
		t.Fatalf("override did not suppress divergence:\n%s", &suppressed)
	}
}
