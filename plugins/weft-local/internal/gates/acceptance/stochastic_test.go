package acceptance

import "testing"

func TestHasBehavioralPhrase(t *testing.T) {
	cases := []struct {
		name string
		ac   string
		want bool
	}{
		{"empty", "", false},
		{"whitespace", "   \n\t", false},
		{"verb returns", "the API returns the user", true},
		{"verb logs error", "the worker logs error on retry", true},
		{"verb auto-advances", "the workflow auto-advances on green", true},
		{"verb auto advances no hyphen", "the workflow auto advances on green", true},
		{"verb rolls back", "the migration rolls back on failure", true},
		{"http status 200", "responds with 200 for valid requests", true},
		{"http status non-2xx", "fails open on non-2xx responses", true},
		{"side-effect noun event", "publishes an event when complete", true},
		{"side-effect noun metric", "increments the request metric", true},
		{
			// "update" is itself a behavioral verb (it describes a side
			// effect on something). Structural-vs-behavioral is
			// disambiguated downstream by ShouldRunStochastic via the
			// AC-file-tokens / touched-files overlap check, not here.
			name: "update verb — phrase detector flags it; cost guard handles structural case",
			ac:   "update plugins/weft-local/internal/gates/acceptance/foo.go to do X",
			want: true,
		},
		{"prose with no triggers", "reorganize the directory tree", false},
		{"prose with no triggers — refactor only", "refactor the package layout", false},
		{"verb dispatches", "dispatches the task to a remote worker", true},
		{"side-effect noun cache", "the read populates the cache", true},
		{"http status 4xx", "rejects with 4xx for malformed input", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HasBehavioralPhrase(tc.ac)
			if got != tc.want {
				t.Fatalf("HasBehavioralPhrase(%q) = %v, want %v", tc.ac, got, tc.want)
			}
		})
	}
}

func TestShouldRunStochastic(t *testing.T) {
	type args struct {
		ac           string
		acFilePaths  []string
		touchedPaths []string
	}
	cases := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "empty AC → skip",
			args: args{ac: "", touchedPaths: []string{"foo.go"}},
			want: false,
		},
		{
			name: "empty diff → skip (deterministic already rejected)",
			args: args{ac: "the API returns 200", touchedPaths: nil},
			want: false,
		},
		{
			name: "behavioral AC, no file tokens, non-empty diff → run",
			args: args{
				ac:           "the API returns 200 for valid requests",
				acFilePaths:  nil,
				touchedPaths: []string{"internal/foo.go"},
			},
			want: true,
		},
		{
			name: "behavioral AC, file tokens overlap diff → skip (strong signal)",
			args: args{
				ac:           "update internal/foo.go to return 200",
				acFilePaths:  []string{"internal/foo.go"},
				touchedPaths: []string{"internal/foo.go"},
			},
			want: false,
		},
		{
			name: "structural-only AC, no behavior phrase → skip",
			args: args{
				ac:           "reorganize the directory tree",
				acFilePaths:  nil,
				touchedPaths: []string{"a.go"},
			},
			want: false,
		},
		{
			name: "behavioral AC, file tokens present but no overlap → run",
			args: args{
				// Simulates: AC named files but the deterministic gate
				// already approved (because the AC happened to also
				// touch a different file path on disk). Defensive: in
				// practice the deterministic gate would have rejected.
				ac:           "the api in pkg/foo.go returns 200",
				acFilePaths:  []string{"pkg/foo.go"},
				touchedPaths: []string{"pkg/bar.go"},
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldRunStochastic(tc.args.ac, tc.args.acFilePaths, tc.args.touchedPaths)
			if got != tc.want {
				t.Fatalf("ShouldRunStochastic = %v, want %v (case=%s)", got, tc.want, tc.name)
			}
		})
	}
}
