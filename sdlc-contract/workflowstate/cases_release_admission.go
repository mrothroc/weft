package workflowstate

func releaseAdmissionCases() []Case {
	const source = pluginTests + "workflowstate_conformance_test.go :: TestWeftLocalWorkflowStateConformance"
	approved := &ApprovalPair{ApprovedBy: "operator", Reason: "release exception"}
	planned := Expectation{
		Result:          Result{Code: "INVALID_PARAMS", ErrorKind: "release_not_in_progress", Status: "todo"},
		MessageContains: []string{`is still in "planned"`, "pass plan_review and flip to in_progress"},
	}
	half := Expectation{
		Result:          Result{Code: "INVALID_PARAMS", ErrorKind: "incomplete_claim_waiver", Status: "todo"},
		MessageContains: []string{"claim_waiver_approved_by and claim_waiver_reason are both required together"},
	}
	return []Case{
		{
			ID: "release-admission-claim", Why: "A new claim requires a started release",
			SourceTests: []string{source},
			Scenario: Scenario{Definition: stock(), InitialStatus: "todo", ReleaseStatus: "planned",
				Operations: []Operation{{Kind: "claim"}, {Kind: "activate_release"}, {Kind: "claim"}}},
			Want: []Expectation{planned, {Result: Result{Status: "todo"}}, {Result: Result{Status: "claimed", Owner: "owner"}}},
		},
		{
			ID: "release-admission-one-shot", Why: "A waiver authorizes and audits only the current action",
			SourceTests: []string{source},
			Scenario: Scenario{Definition: stock(), InitialStatus: "todo", ReleaseStatus: "planned", Operations: []Operation{
				{Kind: "claim", ReleaseApproval: &ApprovalPair{ApprovedBy: "operator"}},
				{Kind: "claim", ReleaseApproval: &ApprovalPair{Reason: "reason"}},
				{Kind: "claim", ReleaseApproval: approved},
				{Kind: "finish_release_checked"},
				{Kind: "begin_release_checked"},
				{Kind: "begin_release_checked", ReleaseApproval: &ApprovalPair{ApprovedBy: "operator", Reason: "work exception"}},
				{Kind: "finish_release_checked"},
			}},
			Want: []Expectation{
				half, half,
				{Result: Result{Status: "claimed", Owner: "owner", ReleaseApproval: approved}},
				{Result: Result{Code: "INVALID_PARAMS", ErrorKind: "release_check_required", Status: "claimed", Owner: "owner"},
					MessageContains: []string{"move to in_progress"}},
				{Result: Result{Code: "INVALID_PARAMS", ErrorKind: "release_not_in_progress", Status: "claimed", Owner: "owner"}, MessageContains: planned.MessageContains},
				{Result: Result{Status: "in_progress", Owner: "owner", ReleaseApproval: &ApprovalPair{ApprovedBy: "operator", Reason: "work exception"}}},
				{Result: Result{Status: "completed"}},
			},
		},
	}
}
