package plugin

import (
	"fmt"
	"strings"
	"testing"
)

func TestPlacementManifest(t *testing.T) {
	for _, tc := range []struct {
		name, category, trust, second, transport string
		valid                                    bool
	}{
		{"edge-1", "worker", "cloud", "", "stdio", true},
		{"edge-1", "worker", "cloud", "", "", true},
		{"pool", "worker", "cloud", "", "stdio", false},
		{"adhoc", "worker", "cloud", "", "stdio", false},
		{"Edge", "worker", "cloud", "", "stdio", false},
		{"", "worker", "cloud", "", "stdio", false},
		{"edge-1", "worker", "", "", "stdio", false},
		{"edge-1", "", "cloud", "", "stdio", false},
		{"edge-1", "worker", "cloud", ",{\"name\":\"placement:edge-1\",\"category\":\"worker\",\"trust\":\"cloud\"}", "stdio", false},
		{"edge-1", "worker", "cloud", "", "http", false},
	} {
		capabilities := fmt.Sprintf(`[{"name":"placement:%s","category":"%s","trust":"%s"}%s]`, tc.name, tc.category, tc.trust, tc.second)
		raw := fmt.Sprintf(`{"name":"edge","version":"1","entry_point":"edge","transport":"%s","components":{"daemon":{"enabled":true,"capabilities":%s}}}`, tc.transport, capabilities)
		_, err := ParsePackageManifest([]byte(raw))
		if (err == nil) != tc.valid {
			t.Errorf("manifest %s: %v", raw, err)
		}
	}
}

// TestPlacementManifestRefusalNamesRequiredValues pins the refusal text: it
// names each required value literally, so an author can fix the manifest from
// the message alone.
func TestPlacementManifestRefusalNamesRequiredValues(t *testing.T) {
	raw := `{"name":"edge","version":"1","entry_point":"edge","transport":"stdio","components":{"daemon":{"enabled":true,"capabilities":[{"name":"placement:edge-1","category":"worker","trust":"local"}]}}}`
	_, err := ParsePackageManifest([]byte(raw))
	want := `component "daemon": invalid placement capability, expected placement:<name> with category "worker", trust "cloud" and transport "stdio"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %v, want it to contain %q", err, want)
	}
}
