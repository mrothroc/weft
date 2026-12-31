//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

const dependencyRefusalReason = "implementation_dependencies_blocked_unfinished_direct_dependencies_2161818083893659443_remove_dep_task_id_432301087142724241_dep"

func TestAdhocProviderDependencyRefusalIsTypedPolicyRefusal(t *testing.T) {
	deps, engine, policy := adhoctest.Ranged(t, adhoctest.BaselineWorkflow, &adhoctest.BaselineGates{})
	scope := daemonproto.AdhocAttachmentScope{
		Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store",
		ProviderPartition: "partition", SourceRoot: policy.Root,
	}
	policy.Driver = adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		policy.Calls = append(policy.Calls, p.Operation.Kind)
		if p.Operation.Kind == "reserve" {
			return "", errors.New(dependencyRefusalReason)
		}
		return "active", nil
	})
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
	if err == nil {
		t.Fatal("dispatch succeeded despite provider dependency refusal")
	}
	d := dispatch.DiagnoseAdhoc(out, err)
	if d == nil {
		t.Fatal("dependency refusal produced no diagnostic")
	}
	if d.ErrorKind != "implementation_dependencies_blocked" {
		t.Fatalf("error_kind = %q, want implementation_dependencies_blocked (diagnostic=%+v err=%v)", d.ErrorKind, d, err)
	}
	if d.Cause == "The host could not finish the reported preparation step." ||
		!strings.Contains(strings.ToLower(d.Cause), "dependenc") {
		t.Fatalf("cause does not describe the provider dependency policy refusal: %q", d.Cause)
	}
	if d.NextStep == "Correct the reported source, task or executor problem before dispatch." ||
		!strings.Contains(d.NextStep, "remove_dep") {
		t.Fatalf("next step does not give the dependency policy remedy: %q", d.NextStep)
	}
	if strings.Contains(err.Error(), "ad hoc authority conflict") || strings.Contains(d.Message, "ad hoc authority conflict") {
		t.Fatalf("provider policy refusal appended authority conflict: err=%q message=%q", err, d.Message)
	}
	if !strings.Contains(d.Message, "2161818083893659443") {
		t.Fatalf("diagnostic message lost the blocker id: %q", d.Message)
	}
	if len(engine.Roots()) != 0 {
		t.Fatalf("dependency refusal launched an engine: %v", engine.Roots())
	}
}
