package daemonproto

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var maintenanceKeyPins = map[string]string{
	"MaintenanceTarget":       "owner_id store_id root",
	"MaintenancePlanRef":      "plan_id manifest_digest digest",
	"MaintenancePayload":      "format digest data",
	"MaintenanceSession":      "target plan session_id epoch principal_id",
	"MaintenanceSource":       "source_id owner_id store_id root aliases identity schema_digest logical_digest export_digest preconditions_clear precondition_digest inventory_request snapshot_request payload",
	"MaintenanceArtifact":     "artifact_id source_id source_identity format schema_digest logical_digest content_digest size_bytes offset data complete",
	"MaintenanceReceipt":      "receipt_id operation_id command_digest epoch acknowledged_at payload_digest result_digest before_checkpoints after_checkpoints",
	"MaintenanceCheckpoint":   "target plan source_id source_identity sequence digest parent_digest source_digest export_digest schema_digest cause_receipt_id",
	"MaintenanceExport":       "issuer plan_id manifest_digest source_id source_identity snapshot_id kind dataset_digest first_ordinal record_count total_records complete artifact_id artifact_digest checkpoint payload",
	"MaintenanceCommand":      "target plan session_id principal_id command_id operation_id input_export_ids input_digest expected_checkpoints payload digest",
	"MaintenanceRequest":      "version session operation_id sources targets payload prepare cursor limit snapshot_id artifact_id offset max_bytes mode inputs commands",
	"MaintenanceResult":       "version session phase prepared snapshot_id next_cursor sources receipts checkpoints commands required_sources snapshot_required artifacts exports payload",
	"MaintenanceErrorDetails": "error_kind method operation_id session_id",
}

func checkMaintenanceTypeInventory(dir string) error {
	entries, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	names := map[string]bool{}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "maintenance") || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
		if e != nil {
			return e
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if typ, ok := n.(*ast.TypeSpec); ok && typ.Name.IsExported() && strings.HasPrefix(typ.Name.Name, "Maintenance") {
				names[typ.Name.Name] = true
			}
			return true
		})
	}
	if len(names) != len(maintenanceKeyPins) {
		return fmt.Errorf("maintenance public type count %d, want %d", len(names), len(maintenanceKeyPins))
	}
	for name := range names {
		if _, ok := maintenanceKeyPins[name]; !ok {
			return fmt.Errorf("unregistered public type %s", name)
		}
	}
	return nil
}

func TestMaintenanceSessionLiteralPins(t *testing.T) {
	if e := checkMaintenanceTypeInventory("."); e != nil {
		t.Fatal(e)
	}
	values := []any{MaintenanceTarget{}, MaintenancePlanRef{}, MaintenancePayload{}, MaintenanceSession{}, MaintenanceSource{}, MaintenanceArtifact{}, MaintenanceReceipt{}, MaintenanceCheckpoint{}, MaintenanceExport{}, MaintenanceCommand{}, MaintenanceRequest{}, MaintenanceResult{}, MaintenanceErrorDetails{}}
	for _, v := range values {
		typ := reflect.TypeOf(v)
		keys := []string{}
		for _, f := range reflect.VisibleFields(typ) {
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			keys = append(keys, key)
		}
		if !slices.Equal(keys, strings.Fields(maintenanceKeyPins[typ.Name()])) {
			t.Fatal("literal key drift", typ.Name(), keys)
		}
	}
	// Mutation control runs the exact inventory checker against a temporary copy.
	source, e := os.ReadFile("maintenance_session.go")
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := root.Close(); e != nil {
			t.Error(e)
		}
	}()
	if e = root.WriteFile("maintenance_session.go", append(source, []byte("\ntype MaintenanceUnexpected struct{}\n")...), 0600); e != nil {
		t.Fatal(e)
	}
	if e = checkMaintenanceTypeInventory(dir); e == nil {
		t.Fatal("inventory guard missed an added public type")
	}
	raw, e := os.ReadFile("testdata/maintenance-session-state-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	p, e := DecodeMaintenanceStateParams(raw)
	if e != nil {
		t.Fatal("canonical fixture refused", e)
	}
	encoded, e := EncodeMaintenanceParams(MethodMaintenanceSessionState, p)
	if e != nil {
		t.Fatal(e)
	}
	a, e := DispatchRequestDigest(raw)
	if e != nil {
		t.Fatal(e)
	}
	b, e := DispatchRequestDigest(encoded)
	if e != nil || a != b {
		t.Fatal("canonical fixture changed", a, b, e)
	}
	var object map[string]json.RawMessage
	if e = json.Unmarshal(raw, &object); e != nil {
		t.Fatal(e)
	}
	if len(object) != len(maintenanceFields(MethodMaintenanceSessionState)) {
		t.Fatal("fixture profile drift")
	}
}
