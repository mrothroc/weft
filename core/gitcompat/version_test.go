package gitcompat

import "testing"

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		output   string
		expected [3]int
		valid    bool
	}{
		{"git version 2.39.5\n", [3]int{2, 39, 5}, true},
		{"git version 2.39\n", [3]int{2, 39, 0}, true},
		{"git version 2.39.5 (vendor-private-metadata)\n", [3]int{2, 39, 5}, true},
		{"git version 2.39.99999\n", [3]int{}, false},
		{"git version 22222.39.5\n", [3]int{}, false},
		{"git version 2.39.5private\n", [3]int{}, false},
		{"git version 2.39.5\r\n", [3]int{}, false},
	} {
		version, ok := ParseVersion(tc.output)
		if ok != tc.valid || ok && version != tc.expected {
			t.Errorf("version parsing: %q -> %v %t", tc.output, version, ok)
		}
	}
}
