package workflows

import (
	"bytes"
	"strings"
	"testing"
)

func TestBundledStartupStatusProjection(t *testing.T) {
	for _, marked := range []bool{true, false} {
		name := "marked route boots"
		if !marked {
			name = "unmarked route refused"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			definitions, err := Bundled()
			if err != nil {
				t.Fatal(err)
			}
			if !marked {
				definitions["software-engineering"] = bytes.ReplaceAll(definitions["software-engineering"], []byte("    status_projection: claimed\n"), nil)
			}
			err = validateLifecycleWorkflowMap(definitions)
			if marked {
				if err != nil {
					t.Fatalf("startup rejected marked route: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unknown task status state(s): design_claimed") {
				t.Fatalf("startup did not refuse unmarked unknown route: %v", err)
			}
		})
	}
}
