package pluginserver

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func TestAdhocReserveReturnsTypedClaimRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prepare    func(*testing.T, *coordFixture)
		wantReason string
		wantText   string
	}{
		{
			name: "claimed-by-other",
			prepare: func(t *testing.T, f *coordFixture) {
				t.Helper()
				if _, err := newRootTaskService(f.store, f.root).TransitionTask(t.Context(), f.task, service.TaskTransitionCommand{
					Status: model.TaskStatusClaimed, ClaimedBy: "other-actor", Force: true, SkipAudit: true,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: daemonproto.RefusalKindClaimedByOther,
			wantText:   "claimed by",
		},
		{
			name: "status-not-claimable",
			prepare: func(t *testing.T, f *coordFixture) {
				t.Helper()
				if _, err := newRootTaskService(f.store, f.root).TransitionTask(t.Context(), f.task, service.TaskTransitionCommand{
					Status: model.TaskStatusBlocked, Force: true, SkipAudit: true,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: daemonproto.RefusalKindStatusNotClaimable,
			wantText:   "cannot claim task in status",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCoordFixture(t)
			tc.prepare(t, f)
			p := f.issue(t, f.request(t, "reserve"))
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			response, err := f.registry.HandleRequest(t.Context(), "claim-refusal", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw)
			if err != nil {
				t.Fatal(err)
			}
			result, err := daemonproto.DecodeAdhocEffectResult(response, p)
			if err != nil {
				t.Fatal(err)
			}
			if result.Receipt.Phase != "refused" || result.Receipt.RefusalKind != tc.wantReason {
				t.Fatalf("receipt = %+v, want refused kind %q", result.Receipt, tc.wantReason)
			}
			if !strings.Contains(result.Receipt.Refusal, tc.wantText) {
				t.Fatalf("refusal %q lacks %q", result.Receipt.Refusal, tc.wantText)
			}
		})
	}
}
