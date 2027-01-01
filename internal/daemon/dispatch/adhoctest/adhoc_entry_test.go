//go:build unix

package adhoctest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestAdhocEntryDeclineBeforeReservation(t *testing.T) {
	for _, tc := range []struct {
		entry, revision string
		force           bool
	}{
		{"review", "rev-a", false}, {"beta", "rev-b", true}, {"beta", "", false},
	} {
		t.Run(tc.entry+tc.revision, func(t *testing.T) {
			deps, engine, policy := Ranged(t, BaselineWorkflow, &BaselineGates{})
			policy.Current = tc.entry
			version := 1
			var history []string
			call := deps.Adhoc.TaskCall
			deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodTaskAdhocReserve {
					policy.Current = "held"
					version++
					history = append(history, policy.Current)
				}
				return call(ctx, method, raw)
			}
			refuse := true
			deps.WorkflowStartStateResolver = StartResolver(func(_ context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
				if !refuse || !req.FreshAdhoc {
					return dispatch.WorkflowStartStateAnswer{StartState: "alpha", ProcessName: "opaque-baseline"}, nil
				}
				pe := daemonproto.ErrorWithKindAndReason(daemonproto.CodeWorkflowStartDeclined, "private detail", daemonproto.ErrorKindWorkflowStartDeclined, "entry_not_admitted")
				pe.Details["entry_state"] = tc.entry
				pe.Details["working_entry_state"] = "alpha"
				if tc.revision != "" {
					pe.Details["approved_revision"] = tc.revision
				}
				return dispatch.WorkflowStartStateAnswer{}, pe
			})
			input := Input()
			input.Prompt = ""
			input.Workflow = "opaque-baseline"
			input.TaskID = "item"
			input.Force = tc.force
			svc := dispatch.NewService(deps)
			out, err := svc.Dispatch(t.Context(), input)

			if len(policy.Calls) != 0 || len(engine.roots) != 0 || policy.Current != tc.entry || version != 1 || len(history) != 0 || out.RunID != "" {
				t.Fatalf("refusal had effects: calls=%v status=%s launches=%d", policy.Calls, policy.Current, len(engine.roots))
			}
			if _, e := os.Stat(filepath.Join(policy.Root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
				t.Fatalf("created admission store: %v", e)
			}
			var entry *daemonproto.WorkflowEntryDeclinedError
			var wire *transport.ProtocolError
			d := dispatch.DiagnoseAdhoc(out, err)
			if !errors.As(err, &entry) || !errors.As(err, &wire) || d == nil || d.Details["entry_state"] != tc.entry || d.Details["working_entry_state"] != "alpha" || !strings.Contains(d.NextStep, "alpha") || strings.Contains(d.Message, "private detail") {
				t.Fatalf("lost typed entry refusal: %v %+v", err, d)
			}
			if tc.revision != "" && (d.Details["approved_revision"] != tc.revision || !strings.Contains(d.Message, tc.revision)) {
				t.Fatalf("lost revision: %+v", d)
			}
			policy.Current = "alpha"
			refuse = false
			if _, err = svc.Dispatch(t.Context(), input); err != nil || !slices.Contains(policy.Calls, "reserve") || !slices.Contains(policy.Calls, "activate") || len(engine.roots) == 0 {
				t.Fatalf("working entry: calls=%v launches=%d err=%v", policy.Calls, len(engine.roots), err)
			}
		})
	}
}
