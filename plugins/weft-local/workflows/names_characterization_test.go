package workflows

import (
	"reflect"
	"strings"
	"testing"

	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// CHARACTERIZATION: as of E2, weft-local derives the canonical lifecycle-name
// catalog from sdlccontract.Names(). Consumers are order-independent
// (Read performs membership checks; Bundled builds a map), so the previous
// hand-maintained declaration order was unobservable and is gone. weft-local
// still re-exports those lifecycles plus the local-only simple-pipeline
// workflow.
func TestCharacterization_WorkflowNameEnumeration(t *testing.T) {
	if want := sdlccontract.Names(); !reflect.DeepEqual(contractWorkflowNames, want) {
		t.Fatalf("contractWorkflowNames = %v, want sdlccontract.Names() %v", contractWorkflowNames, want)
	}

	wantLocalPaths := map[string]string{
		"simple-pipeline": "simple-pipeline.yaml",
	}
	if !reflect.DeepEqual(localWorkflowPaths, wantLocalPaths) {
		t.Fatalf("localWorkflowPaths = %v, want %v", localWorkflowPaths, wantLocalPaths)
	}

	if got, want := charSet(contractWorkflowNames), charSet(sdlccontract.Names()); !reflect.DeepEqual(got, want) {
		t.Fatalf("contractWorkflowNames set = %v, want sdlccontract.Names set %v", got, want)
	}
}

func TestCharacterization_BundledWorkflowKeys(t *testing.T) {
	bundled, err := Bundled()
	if err != nil {
		t.Fatalf("Bundled(): %v", err)
	}

	wantKeys := map[string]struct{}{
		"simple-pipeline":      {},
		"software-engineering": {},
		"release-lifecycle":    {},
		"design-lifecycle":     {},
		"escalation-lifecycle": {},
	}
	gotKeys := make(map[string]struct{}, len(bundled))
	for name := range bundled {
		gotKeys[name] = struct{}{}
	}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("Bundled keys = %v, want %v", gotKeys, wantKeys)
	}
	if len(bundled) != 5 {
		t.Fatalf("Bundled() returned %d workflows, want 5", len(bundled))
	}
}

func TestCharacterization_ReadWorkflowNames(t *testing.T) {
	names := append([]string{"simple-pipeline"}, contractWorkflowNames...)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data, err := Read(name)
			if err != nil {
				t.Fatalf("Read(%q): %v", name, err)
			}
			if len(data) == 0 {
				t.Fatalf("Read(%q) returned empty YAML", name)
			}
		})
	}

	_, err := Read("unknown-workflow")
	if err == nil {
		t.Fatal("Read(unknown-workflow) returned nil error")
	}
	if !strings.Contains(err.Error(), "unknown bundled workflow") {
		t.Fatalf("Read(unknown-workflow) error = %q, want unknown bundled workflow", err)
	}
}

func TestCharacterization_MustReadPanicsOnUnknownWorkflow(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("MustRead(unknown-workflow) did not panic")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("MustRead panic value is %T, want string: %v", r, r)
		}
		if !strings.Contains(msg, "unknown bundled workflow") {
			t.Fatalf("MustRead panic = %q, want unknown bundled workflow", msg)
		}
	}()

	_ = MustRead("unknown-workflow")
}

func charSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, v := range values {
		out[v] = struct{}{}
	}
	return out
}
