//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

type claimDispatchCase struct{ enforce, waive bool }

func TestAdhocDispatchCarriesDesignClearance(t *testing.T) {
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{claim: &claimDispatchCase{waive: true}}, false, false)
}

func TestAdhocDispatchEnforcesClaimAuthorship(t *testing.T) {
	for _, tc := range []claimDispatchCase{{}, {enforce: true}, {enforce: true, waive: true}} {
		t.Run(fmt.Sprintf("enforce-%t/waive-%t", tc.enforce, tc.waive), func(t *testing.T) {
			testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{claim: &tc}, false, false)
		})
	}
}

func (tc claimDispatchCase) run(t *testing.T, f *coordFixture, deps dispatch.Deps, input dispatch.DispatchInput, engine *adhocPolicyEngine) {
	ctx := t.Context()
	tasks := service.NewTaskService(service.DepsFromFullStore(f.store))
	if _, err := tasks.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true}); err != nil {
		t.Fatal(err)
	}
	seedBridgeDesignApproval(t, f.store, tasks, f.task, "previous-author", model.DesignApprovalAttestation)
	before, err := tasks.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	proof := readApprovedProof(t, f)
	deps.Adhoc.ClaimReporting = true
	input.Force = false
	engine.deliver = func(root string) error {
		if err := os.WriteFile(filepath.Join(root, "delivery.txt"), []byte("local delivery\n"), 0600); err != nil {
			return err
		}
		pruneGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "delivery")
		return nil
	}
	want := "MISMATCH"
	if tc.waive {
		input.ClaimHandoff = daemonproto.ClaimHandoff{Actor: "operator-X", Reason: "author session ended"}
		want = "WAIVED"
	}
	// An exact delivery replay must return the original receipt and no new audit.
	call := deps.Adhoc.TaskCall
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		first, e := call(ctx, method, raw)
		if e != nil || method != daemonproto.MethodTaskAdhocReserve {
			return first, e
		}
		second, e := call(ctx, method, raw)
		if e != nil {
			return nil, e
		}
		var original, replay daemonproto.AdhocEffectResult
		if json.Unmarshal(first, &original) != nil || json.Unmarshal(second, &replay) != nil || !replay.Historical || !reflect.DeepEqual(original.Receipt, replay.Receipt) {
			t.Errorf("reserve replay did not preserve the claim result")
		}
		return second, nil
	}
	out, err := dispatch.NewService(deps).Dispatch(ctx, input)
	if proof != readApprovedProof(t, f) {
		t.Fatal("claim changed the approved design")
	}
	if tc.enforce && !tc.waive {
		d := dispatch.DiagnoseAdhoc(out, err)
		after, e := f.store.GetTask(ctx, f.task)
		if e != nil || !before.UpdatedAt.Equal(after.UpdatedAt) || engine.calls != 0 || out.Authorship != nil || d == nil || d.ErrorKind != "claim_authorship_mismatch" || !strings.Contains(d.NextStep, "--design-cleared-by") || !strings.Contains(d.NextStep, "--design-cleared-reason") {
			t.Fatalf("expected actionable refusal without mutation: %+v err=%v read=%v calls=%d", d, err, e, engine.calls)
		}
		return
	}
	if err != nil || out.Authorship == nil || out.Authorship.Outcome != want || engine.calls == 0 {
		t.Fatalf("assessment=%+v calls=%d err=%v", out.Authorship, engine.calls, err)
	}
	raw, err := f.plugin.HandleRequest(ctx, "tasks", json.RawMessage(fmt.Sprintf(`{"action":"list_status_history","task_id":%q}`, f.task)))
	if err != nil {
		t.Fatal(err)
	}
	var history struct {
		History []struct {
			NewStatus string `json:"new_status"`
			ChangedBy string `json:"changed_by"`
			Reason    string `json:"change_reason"`
		}
	}
	if err = json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, row := range history.History {
		if row.NewStatus != "claimed" || !strings.HasPrefix(row.Reason, "task claimed") {
			continue
		}
		claims++
		reason := "task claimed"
		if tc.waive {
			reason = "task claimed under audited design-authorship handoff by operator-X: author session ended"
		}
		if row.Reason != reason || row.ChangedBy == "" || row.ChangedBy == "operator-X" || !strings.Contains(out.Authorship.Reason, row.ChangedBy) {
			t.Fatalf("wrong audit: %+v", row)
		}
	}
	if claims != 1 {
		t.Fatalf("expected one claim: %s", raw)
	}
}
