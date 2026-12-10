package listpaging

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCheckRejectsBrokenPaging(t *testing.T) {
	const limit, budget = 4, 1024
	rows := []Row{
		{ID: "first", Fields: map[string]string{"body": "first body"}},
		{ID: "second", Fields: map[string]string{"body": "escaped <é\n content"}},
	}
	for _, tc := range []struct {
		mutation string
		want     string
	}{
		{mutation: "control"},
		{mutation: "over budget", want: "page bytes"},
		{mutation: "duplicate", want: "row ID"},
		{mutation: "heavy field removed", want: "field"},
		{mutation: "missing continuation", want: "has_more"},
		{mutation: "stale continuation", want: "has_more"},
		{mutation: "wrong count", want: "count"},
	} {
		t.Run(tc.mutation, func(t *testing.T) {
			fixture := Fixture{
				Shape: Shape{RowsKey: "items", IDKey: "id", PaginationKey: "pagination", CountKey: "count"},
				Rows:  rows,
				Read: func(requestLimit, offset int) (Response, error) {
					if requestLimit != limit || offset < 0 || offset >= len(rows) {
						return Response{}, fmt.Errorf("unexpected request limit=%d offset=%d", requestLimit, offset)
					}
					row := rows[offset]
					if tc.mutation == "duplicate" {
						row = rows[0]
					}
					item := map[string]string{"id": row.ID, "body": row.Fields["body"]}
					if tc.mutation == "heavy field removed" {
						delete(item, "body")
					}
					page := map[string]any{"limit": limit, "offset": offset, "count": 1, "has_more": offset == 0}
					switch tc.mutation {
					case "missing continuation":
						delete(page, "has_more")
					case "stale continuation":
						page["has_more"] = false
					case "wrong count":
						page["count"] = limit
					}
					result := map[string]any{"items": []map[string]string{item}, "pagination": page}
					if tc.mutation == "over budget" {
						result["metadata"] = strings.Repeat("x", budget)
					}
					raw, err := json.Marshal(result)
					return Response{Raw: raw}, err
				},
			}
			err := Check(Case{Budget: budget, Limit: limit, Mode: Walk}, fixture)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckBareArrayAndRefusal(t *testing.T) {
	for _, mode := range []Mode{Walk, SingleRow, Metadata} {
		t.Run(string(mode), func(t *testing.T) {
			fixture := Fixture{
				Shape: Shape{IDKey: "id"},
				Rows:  []Row{{ID: "one"}, {ID: "two"}},
				Read: func(_ int, offset int) (Response, error) {
					if mode != Walk {
						return Response{Refusal: &Refusal{Code: "FRAME_TOO_LARGE", Cause: string(mode), Offset: offset, Budget: 1024}}, nil
					}
					return Response{Raw: []byte([]string{`[{"id":"one"}]`, `[{"id":"two"}]`, `[]`}[offset])}, nil
				},
			}
			if err := Check(Case{Budget: 1024, Limit: 8, Mode: mode}, fixture); err != nil {
				t.Fatal(err)
			}
		})
	}
}
