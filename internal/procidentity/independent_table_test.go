package procidentity

import (
	"context"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestM0IndependentNativeTable(t *testing.T) {
	// Even a supplied child-only scope must not narrow the fresh native table.
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 2, Group: 2, Birth: "not-a-native-birth"}})
	table, err := CaptureIndependentTable(ctx)
	if err != nil {
		t.Fatalf("independent native table unavailable: %v", err)
	}
	found := false
	for _, row := range table.Processes {
		if row.Process.PID == os.Getpid() {
			found = true
			if row.Identity.Exe == "" || row.Process.Birth == "" {
				t.Fatal("missing executable/birth evidence")
			}
		}
	}
	if !found {
		t.Fatal("native table was narrowed by the supplied scope")
	}
}

func TestM0IndependentInspectionContext(t *testing.T) {
	parent, cancelParent := context.WithCancel(execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 2, Group: 2, Birth: "scope"}}))
	defer cancelParent()
	ctx, cancel := independentInspectionContext(parent)
	defer cancel()
	if _, scoped := execproc.CensusScopeFromContext(ctx); scoped {
		t.Fatal("independent inspection inherited a projection scope")
	}
	cancelParent()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("independent inspection lost parent cancellation")
	}
}
