package sqlpaging

import (
	"reflect"
	"strings"
	"testing"
)

func TestAppend(t *testing.T) {
	tests := []struct {
		name      string
		limit     int
		offset    int
		wantQuery string
		wantArgs  []any
	}{
		{name: "limit only", limit: 2, wantQuery: "SELECT 1 LIMIT ?", wantArgs: []any{"where", 2}},
		{name: "offset only", offset: 3, wantQuery: "SELECT 1 LIMIT ? OFFSET ?", wantArgs: []any{"where", -1, 3}},
		{name: "offset with negative limit", limit: -5, offset: 3, wantQuery: "SELECT 1 LIMIT ? OFFSET ?", wantArgs: []any{"where", -1, 3}},
		{name: "both", limit: 2, offset: 3, wantQuery: "SELECT 1 LIMIT ? OFFSET ?", wantArgs: []any{"where", 2, 3}},
		{name: "neither", wantQuery: "SELECT 1", wantArgs: []any{"where"}},
		{name: "negative offset is no offset", limit: 2, offset: -1, wantQuery: "SELECT 1 LIMIT ?", wantArgs: []any{"where", 2}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotQuery, gotArgs := Append("SELECT 1", []any{"where"}, tc.limit, tc.offset)
			if gotQuery != tc.wantQuery {
				t.Fatalf("query = %q, want %q", gotQuery, tc.wantQuery)
			}
			if !reflect.DeepEqual(gotArgs, tc.wantArgs) {
				t.Fatalf("args = %#v, want %#v", gotArgs, tc.wantArgs)
			}
			if strings.Contains(gotQuery, "-1") {
				t.Fatalf("query contains interpolated paging sentinel: %q", gotQuery)
			}
			limitAt, offsetAt := strings.Index(gotQuery, "LIMIT"), strings.Index(gotQuery, "OFFSET")
			if offsetAt >= 0 && (limitAt < 0 || limitAt > offsetAt) {
				t.Fatalf("LIMIT must precede OFFSET in %q", gotQuery)
			}
		})
	}
}
