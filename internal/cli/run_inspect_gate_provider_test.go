//go:build darwin || linux

package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestRunInspectReportsGateProviderForNonProjectRoot seeds the keyed ad hoc
// state root of a NON-project --root (the resolver path, never <root>/.weft) and
// proves run inspect reports the serving plugin for each host-recorded gate
// evaluation. A task-backed record would live in the plugin store and is out of
// scope for this host-owned reader.
func TestRunInspectReportsGateProviderForNonProjectRoot(t *testing.T) {
	source := t.TempDir() // no .weft marker: a non-project source
	inputs := runtimepath.Capture()
	resolved, err := adhocstate.Ensure(t.Context(), inputs, source)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Runtime {
		t.Fatalf("fixture source must be non-project: %+v", resolved)
	}
	dbPath := filepath.Join(resolved.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	fail := `{"version":1,"kind":"fail","value":{"reason":"fixture failure"}}`
	served := `{"version":1,"kind":"gate_evaluation","value":{"schema_version":2,"effort":"high","evaluation_id":"one","outcome":"passed","policy_action":"none","unavailable_reason":"","diagnostic":"","task_id":"","engine":"pig","model":"m","provider":"fixture-review","gate_name":"code_review","attempt":1,"passed":true,"violations":[]}}`
	unserved := `{"version":1,"kind":"gate_evaluation","value":{"schema_version":1,"evaluation_id":"two","outcome":"unavailable","policy_action":"fail","unavailable_reason":"provider_unavailable","diagnostic":"","task_id":"","engine":"pig","model":"m","provider":"","gate_name":"code_review","attempt":2,"passed":false,"violations":[]}}`
	if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('op-terminal','fixture',1,'fail','confirmed',?),('op-gate-one','fixture',1,'gate_evaluation','confirmed',?),('op-gate-two','fixture',2,'gate_evaluation','confirmed',?)", fail, served, unserved); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&output)
	cmd.Flags().String("root", source, "")
	cmd.Flags().String("run-id", "fixture", "")
	if err := runInspect(cmd, nil, runtimepath.CaptureProcess()); err != nil {
		t.Fatal(err)
	}
	var report struct {
		RunID           string `json:"run_id"`
		GateEvaluations []struct {
			Effort   *string `json:"effort"`
			GateName string  `json:"gate_name"`
			Provider string  `json:"provider"`
			Outcome  string  `json:"outcome"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatalf("decode %q: %v", output.String(), err)
	}
	if report.RunID != "fixture" || len(report.GateEvaluations) != 2 {
		t.Fatalf("run inspect gate evaluations: %+v", report)
	}
	if e := report.GateEvaluations[0].Effort; e == nil || *e != "high" || report.GateEvaluations[1].Effort != nil {
		t.Fatal(output.String())
	}
	if report.GateEvaluations[0].Provider != "fixture-review" || report.GateEvaluations[0].GateName != "code_review" {
		t.Fatalf("served evaluation lost its provider: %+v", report.GateEvaluations[0])
	}
	if report.GateEvaluations[1].Provider != "" || report.GateEvaluations[1].Outcome != "unavailable" {
		t.Fatalf("unserved evaluation must report an explicit empty provider: %+v", report.GateEvaluations[1])
	}
}
