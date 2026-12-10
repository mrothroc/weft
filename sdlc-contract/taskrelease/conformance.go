// Package taskrelease defines portable conformance cases for admitting a task
// into an in-progress release through a provider's public task operations.
package taskrelease

import (
	"reflect"
	"strings"
)

type Scenario struct {
	Name             string
	Operation        string
	ReleaseStatus    string
	BacklogLabel     bool
	ExistingMember   bool
	FromOtherRelease bool
	OmitDestination  bool
	ApprovedBy       *string
	Reason           *string
}

type Observation struct {
	ErrorCode    string
	ErrorKind    string
	ErrorMessage string
	IsMember     bool
	Unchanged    bool
	Approvals    []Approval
}

type Approval struct {
	Operation              string
	ApprovedBy             string
	Reason                 string
	EventKind              string
	TaskMatches            bool
	ReleaseMatches         bool
	PreviousReleaseMatches bool
	StatusUnchanged        bool
}

type Adapter interface {
	Observe(ConformanceT, Scenario) Observation
}

type ConformanceT interface {
	Helper()
	Fatalf(string, ...any)
}

func RunConformance(t ConformanceT, adapter Adapter) {
	t.Helper()
	if adapter == nil {
		t.Fatalf("task release conformance requires a provider adapter")
		return
	}
	by, reason, blank := " operator ", " urgent repair ", " "
	for _, tc := range []struct {
		scenario Scenario
		want     Observation
	}{
		{Scenario{Name: "active create needs approval", Operation: "create", ReleaseStatus: "in_progress"},
			Observation{ErrorKind: "release_addition_approval_required", Unchanged: true}},
		{Scenario{Name: "active update needs approval", Operation: "update", ReleaseStatus: "in_progress"},
			Observation{ErrorKind: "release_addition_approval_required", Unchanged: true}},
		{Scenario{Name: "active create approves and audits", Operation: "create", ReleaseStatus: "in_progress", ApprovedBy: &by, Reason: &reason},
			Observation{IsMember: true, Approvals: expectedApproval("create")}},
		{Scenario{Name: "active update approves and audits", Operation: "update", ReleaseStatus: "in_progress", FromOtherRelease: true, ApprovedBy: &by, Reason: &reason},
			Observation{IsMember: true, Approvals: expectedApproval("update")}},
		{Scenario{Name: "active create refuses half pair", Operation: "create", ReleaseStatus: "in_progress", ApprovedBy: &by},
			Observation{ErrorKind: "release_addition_approval_incomplete", Unchanged: true}},
		{Scenario{Name: "active update refuses blank actor", Operation: "update", ReleaseStatus: "in_progress", ApprovedBy: &blank, Reason: &reason},
			Observation{ErrorKind: "release_addition_approval_incomplete", Unchanged: true}},
		{Scenario{Name: "planned create", Operation: "create", ReleaseStatus: "planned"},
			Observation{IsMember: true}},
		{Scenario{Name: "backlog update", Operation: "update", ReleaseStatus: "planned", BacklogLabel: true},
			Observation{IsMember: true}},
		{Scenario{Name: "completed release still accepts membership", Operation: "create", ReleaseStatus: "deployed"},
			Observation{IsMember: true}},
		{Scenario{Name: "cancelled release still accepts membership", Operation: "update", ReleaseStatus: "cancelled"},
			Observation{IsMember: true}},
		{Scenario{Name: "archived release still accepts membership", Operation: "create", ReleaseStatus: "archived"},
			Observation{IsMember: true}},
		{Scenario{Name: "ordinary edit of active member", Operation: "update", ReleaseStatus: "in_progress", ExistingMember: true, OmitDestination: true},
			Observation{IsMember: true}},
		{Scenario{Name: "repeat active destination", Operation: "update", ReleaseStatus: "in_progress", ExistingMember: true},
			Observation{IsMember: true}},
		{Scenario{Name: "approval on a title edit is refused", Operation: "update", ReleaseStatus: "in_progress", ExistingMember: true, OmitDestination: true, ApprovedBy: &by, Reason: &reason},
			Observation{ErrorKind: "release_addition_approval_not_applicable", IsMember: true, Unchanged: true}},
		{Scenario{Name: "approval on same destination is refused", Operation: "update", ReleaseStatus: "in_progress", ExistingMember: true, ApprovedBy: &by, Reason: &reason},
			Observation{ErrorKind: "release_addition_approval_not_applicable", IsMember: true, Unchanged: true}},
	} {
		got := adapter.Observe(t, tc.scenario)
		if tc.want.ErrorKind != "" {
			tc.want.ErrorCode = "INVALID_PARAMS"
			for _, field := range []string{"release_addition_approved_by", "release_addition_reason"} {
				if !strings.Contains(got.ErrorMessage, field) {
					t.Fatalf("%s: error remedy %q does not name %s", tc.scenario.Name, got.ErrorMessage, field)
					return
				}
			}
		}
		got.ErrorMessage = ""
		if len(got.Approvals) == 0 {
			got.Approvals = nil
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: got %+v, want %+v", tc.scenario.Name, got, tc.want)
			return
		}
	}
}

func expectedApproval(operation string) []Approval {
	return []Approval{{
		EventKind: "release_addition_approved", Operation: operation, ApprovedBy: "operator", Reason: "urgent repair",
		TaskMatches: true, ReleaseMatches: true, PreviousReleaseMatches: true, StatusUnchanged: true,
	}}
}
