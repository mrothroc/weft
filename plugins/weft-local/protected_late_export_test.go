package weftlocal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestM0LateStarterExportAtProtectedStore(t *testing.T) {
	for _, kind := range []string{"direct", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			p := testPlugin(t)
			root := t.TempDir()
			target := filepath.Join(root, "daemon.db")
			history, err := escalation.NewStore(target)
			if err != nil {
				t.Fatal(err)
			}
			state, err := history.MigrationOwner().State(t.Context())
			closeErr := history.Close()
			if err != nil {
				t.Fatal(err)
			}
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			if state.Phase != "legacy" {
				t.Fatal("fixture already began maintenance", state.Phase)
			}
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			output := target
			if kind == "symlink" {
				output = filepath.Join(root, "export.json")
				if err = os.Symlink(target, output); err != nil {
					t.Fatal(err)
				}
			}
			request, err := json.Marshal(map[string]any{"action": "export", "output": output})
			if err != nil {
				t.Fatal(err)
			}
			// Destination protection is unconditional. Schedule the actual export at
			// the coordinator's pre-Begin cut without asserting host quiescence here.
			// The census classifier has its own injected-table and native controls.
			ready, release := make(chan struct{}), make(chan struct{})
			result := make(chan error, 1)
			ctx := t.Context()
			go func() {
				close(ready)
				<-release
				_, e := p.HandleRequest(ctx, "export", request)
				result <- e
			}()
			<-ready
			close(release)
			if err = <-result; err == nil {
				t.Fatalf("late export crossed protected destination: %s", kind)
			}
			after, err := os.ReadFile(target)
			if err != nil || string(after) != string(before) {
				t.Fatalf("late export changed migrated data: %s: %v", kind, err)
			}
		})
	}
}
