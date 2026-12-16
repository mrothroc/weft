package reviewer

import "testing"

// baseScope returns a request whose fields are all set so a table row can
// change exactly one reviewed-scope field.
func baseScope() Request {
	return Request{
		Version:      1,
		ProjectID:    "project",
		ReleaseID:    "release",
		BaseRef:      "base-ref",
		HeadCommit:   "head-commit",
		Root:         "/repo",
		Guidance:     "check bounds",
		PolicySHA256: "policy-sha",
		Roster: Roster{
			TaskIDs: []string{"t1", "t2"},
			Files:   []File{{Path: "a.go", Status: "M", Bytes: 3, SHA256: "a"}},
		},
	}
}

// TestSameReviewedScope is deliberately field-complete: each row changes one
// scope field and expects a mismatch, so dropping that field from the
// comparator makes the row fail. Reviewer identity fields are the control:
// they must not affect the result.
func TestSameReviewedScope(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Request)
		want   bool
	}{
		{name: "equal", mutate: func(*Request) {}, want: true},
		{name: "project differs", mutate: func(r *Request) { r.ProjectID = "other" }},
		{name: "release differs", mutate: func(r *Request) { r.ReleaseID = "other" }},
		{name: "base ref differs", mutate: func(r *Request) { r.BaseRef = "other" }},
		{name: "head differs", mutate: func(r *Request) { r.HeadCommit = "other" }},
		{name: "root differs", mutate: func(r *Request) { r.Root = "/other" }},
		{name: "guidance differs", mutate: func(r *Request) { r.Guidance = "other" }},
		{name: "policy digest differs", mutate: func(r *Request) { r.PolicySHA256 = "other" }},
		{name: "roster task ids differ", mutate: func(r *Request) { r.Roster.TaskIDs = []string{"t1", "t3"} }},
		{name: "roster task ids length differs", mutate: func(r *Request) { r.Roster.TaskIDs = []string{"t1"} }},
		{name: "roster files differ", mutate: func(r *Request) {
			r.Roster.Files = []File{{Path: "b.go", Status: "A", Bytes: 3, SHA256: "a"}}
		}},
		{name: "roster files length differs", mutate: func(r *Request) { r.Roster.Files = nil }},
		// Control: identity and per-slot fields are deliberately not compared.
		{name: "reviewer identity differs", mutate: func(r *Request) {
			r.InputID = "other-input"
			r.Reviewer = Reviewer{ID: "other", TrustKind: "external", Model: "other-model"}
			r.Focus = "other-focus"
		}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := baseScope()
			b := baseScope()
			tc.mutate(&b)
			if got := SameReviewedScope(a, b); got != tc.want {
				t.Fatalf("SameReviewedScope = %v, want %v", got, tc.want)
			}
		})
	}
}
