package taskpolicy

import (
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func rel(id, name, status string) model.Release {
	return model.Release{ID: id, Name: name, Status: status}
}

var successTerminals = map[string]bool{"deployed": true, "archived": true}

func TestEvaluateReleaseDependencies(t *testing.T) {
	subject := &model.Release{ID: "a", Name: "release-a"}
	for _, tc := range []struct {
		name      string
		blockers  []model.Release
		satisfied map[string]bool
		blocked   bool
		reason    []string
		archived  []string
	}{
		{name: "no dependencies", satisfied: successTerminals},
		{name: "all deployed", blockers: []model.Release{rel("b", "rb", "deployed"), rel("c", "rc", "deployed")}, satisfied: successTerminals},
		{name: "deployed and archived", blockers: []model.Release{rel("b", "rb", "deployed"), rel("c", "rc", "archived")}, satisfied: successTerminals, archived: []string{"rc (c)"}},
		{name: "one planned", blockers: []model.Release{rel("b", "rb", "deployed"), rel("c", "rc", "planned")}, satisfied: successTerminals, blocked: true, reason: []string{"rc (c, status planned)", "remove_dep"}},
		{name: "one in progress", blockers: []model.Release{rel("c", "rc", "in_progress")}, satisfied: successTerminals, blocked: true, reason: []string{"rc (c, status in_progress)"}},
		{name: "one cancelled", blockers: []model.Release{rel("c", "rc", "cancelled")}, satisfied: successTerminals, blocked: true, reason: []string{"rc (c, status cancelled)", "Deploy them first", "remove_dep"}},
		{name: "several blockers all named", blockers: []model.Release{rel("b", "rb", "planned"), rel("c", "rc", "cancelled")}, satisfied: successTerminals, blocked: true, reason: []string{"rb (b, status planned)", "rc (c, status cancelled)"}},
		{name: "empty satisfying set fails closed", blockers: []model.Release{rel("b", "rb", "deployed")}, satisfied: map[string]bool{}, blocked: true, reason: []string{"no success terminal"}},
		{name: "empty satisfying set with no dependencies still fails closed", satisfied: nil, blocked: true, reason: []string{"no success terminal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := EvaluateReleaseDependencies(subject, tc.blockers, tc.satisfied)
			if ev.Blocked != tc.blocked {
				t.Fatalf("Blocked = %v, want %v (reason %q)", ev.Blocked, tc.blocked, ev.Reason)
			}
			for _, want := range tc.reason {
				if !strings.Contains(ev.Reason, want) {
					t.Errorf("reason %q missing %q", ev.Reason, want)
				}
			}
			if !tc.blocked && ev.Reason != "" {
				t.Errorf("unblocked evidence carries a reason: %q", ev.Reason)
			}
			if strings.Join(ev.ArchivedBlockers, "|") != strings.Join(tc.archived, "|") {
				t.Errorf("ArchivedBlockers = %v, want %v", ev.ArchivedBlockers, tc.archived)
			}
		})
	}
}
