package codefiles

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "comma-separated back-compat",
			in:   "/a/b.go,/c/d.go",
			want: []string{"/a/b.go", "/c/d.go"},
		},
		{
			name: "comma-separated trims and drops empties",
			in:   " /a/b.go , , /c/d.go ,",
			want: []string{"/a/b.go", "/c/d.go"},
		},
		{
			name: "single path no comma",
			in:   "/a/b.go",
			want: []string{"/a/b.go"},
		},
		{
			name: "json array",
			in:   `["/a/b.go","/c/d.go"]`,
			want: []string{"/a/b.go", "/c/d.go"},
		},
		{
			name: "json array with path containing comma",
			in:   `["/proj/a,b/file.go","/c/d.go"]`,
			want: []string{"/proj/a,b/file.go", "/c/d.go"},
		},
		{
			name: "json array trims and drops empties",
			in:   `[" /a/b.go ","",  "  "]`,
			want: []string{"/a/b.go"},
		},
		{
			name: "json array whitespace padded",
			in:   `  ["/a/b.go"]  `,
			want: []string{"/a/b.go"},
		},
		{
			name: "empty string",
			in:   "",
			want: []string{},
		},
		{
			name: "malformed json falls back to comma split",
			in:   `["/a/b.go", /c/d.go`,
			want: []string{`["/a/b.go"`, "/c/d.go"},
		},
		{
			name: "json array of non-strings falls back to comma split",
			in:   `[1, 2, 3]`,
			want: []string{"[1", "2", "3]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Parse(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

// TestParseCommaInPathRequiresJSONArray documents the central reason the JSON
// array form exists: a path that legally contains a comma cannot be carried by
// the comma-separated encoding (it would be split into two bogus entries), but
// round-trips correctly through the JSON array form.
func TestParseCommaInPathRequiresJSONArray(t *testing.T) {
	pathWithComma := "/Users/me/project,backup/main.go"

	// Comma-separated form CANNOT represent it (splits into two entries).
	commaSplit := Parse(pathWithComma)
	if len(commaSplit) != 2 {
		t.Fatalf("comma form: expected the comma path to (wrongly) split into 2 entries, got %#v", commaSplit)
	}

	// JSON array form preserves it intact.
	jsonForm := Parse(`["` + pathWithComma + `"]`)
	want := []string{pathWithComma}
	if !reflect.DeepEqual(jsonForm, want) {
		t.Errorf("json form: Parse = %#v, want %#v (comma path must round-trip)", jsonForm, want)
	}
}
