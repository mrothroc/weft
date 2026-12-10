package quest

import (
	"context"
	"testing"
	"time"
)

// TestListQuestsFiltered_Paging pins every limit/offset combination against
// the newest-first order. An offset-only page (offset > 0, no limit) used to
// return an empty set because OFFSET was applied only with a positive Limit.
func TestListQuestsFiltered_Paging(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	var names []string
	for _, name := range []string{"q1", "q2", "q3", "q4"} {
		mustCreateQuest(t, s, CreateQuest{Workstream: "main", Name: name})
		names = append([]string{name}, names...) // newest first
		time.Sleep(2 * time.Millisecond)
	}
	tests := []struct {
		name          string
		limit, offset int
		want          []string
	}{
		{name: "neither", want: names},
		{name: "limit only", limit: 2, want: names[:2]},
		{name: "limit and offset", limit: 2, offset: 1, want: names[1:3]},
		{name: "offset only", offset: 1, want: names[1:]},
		{name: "offset only with negative limit", limit: -1, offset: 2, want: names[2:]},
		{name: "offset past the end", offset: 9, want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ListQuestsFiltered(ctx, QuestFilter{Workstream: "main", Limit: tc.limit, Offset: tc.offset})
			if err != nil {
				t.Fatalf("ListQuestsFiltered: %v", err)
			}
			var gotNames []string
			for _, q := range got {
				gotNames = append(gotNames, q.Name)
			}
			if len(gotNames) != len(tc.want) {
				t.Fatalf("page = %v, want %v", gotNames, tc.want)
			}
			for i := range gotNames {
				if gotNames[i] != tc.want[i] {
					t.Fatalf("page = %v, want %v", gotNames, tc.want)
				}
			}
		})
	}
}
