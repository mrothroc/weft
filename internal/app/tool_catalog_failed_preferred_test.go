package app

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestToolCatalogDecisionFailedPreferredDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		preferred, handle, disabled bool
		rejectedRank, winnerRank    int
		wantBlocked                 bool
	}{
		{"retained handle", true, true, false, 4, 1, true},
		{"nil handle", true, false, false, 4, 1, true},
		{"ordinary failed nonowner", false, true, false, 4, 1, false},
		{"disabled declarer", true, true, true, 4, 1, false},
		{"equal rank", true, true, false, 4, 4, false},
		{"core winner", true, true, false, 4, CoreSourceRank, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := catalogFixture("failed-preferred", 0, tc.rejectedRank, false)
			failed.State = string(plugin.StateFailed)
			failed.PreferredComponentDeclarer, failed.TransportPresent = tc.preferred, tc.handle
			failed.Admitted = nil
			failed.Rejections = unavailableOwnerRejections(failed)
			winner := catalogFixture("survivor", 1, tc.winnerRank, true)
			got := ToolCatalogDecision(toolCatalogInput{
				Plugins: []pluginToolCatalogInput{failed, winner}, Disabled: map[string]bool{failed.Name: tc.disabled},
			})
			if len(got.Selected) != 1 || (got.Selected[0].Blocked != nil) != tc.wantBlocked {
				t.Fatalf("selected=%+v, want blocked=%v", got.Selected, tc.wantBlocked)
			}
			inversions := 0
			for _, d := range got.Diagnostics {
				if d.Kind == catalogInversion {
					inversions++
				}
			}
			if inversions != map[bool]int{true: 1, false: 0}[tc.wantBlocked] {
				t.Fatalf("inversion count=%d, blocked=%v", inversions, tc.wantBlocked)
			}
			if tc.wantBlocked {
				blocked := got.Selected[0].Blocked
				if blocked.Kind != BlockedByInactivePlugin || blocked.RejectedPlugin != failed.Name || !strings.Contains(blocked.Reason, "state failed") {
					t.Fatalf("incorrect inactive refusal: %+v", blocked)
				}
			}
		})
	}
}

func TestFailedPreferredAdmissionRemainsSchemaFree(t *testing.T) {
	for _, tc := range []struct {
		name               string
		component, enabled bool
		wantRejections     int
	}{
		{"enabled preferred", true, true, 1},
		{"disabled component", true, false, 0},
		{"asset only", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm, _, reads := selectionCharacterizationManager(t, []selectionFixture{{
				name: "preferred", source: plugin.SourceProject, owner: tc.component && tc.enabled,
				disabledComponent: tc.component && !tc.enabled, state: string(plugin.StateFailed), admission: "read",
			}})
			inputs, routes := admitToolCatalog(pm)
			if len(inputs) != 1 || len(routes) != 0 || len(inputs[0].Rejections) != tc.wantRejections || *reads != 0 {
				t.Fatalf("inputs=%+v routes=%d reads=%d", inputs, len(routes), *reads)
			}
		})
	}
}
