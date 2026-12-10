package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestManagedTasklessRecordV3Baseline(t *testing.T) {
	p, repo, _ := managedWorktreeFixture(t)
	opts := ProvisionOpts{RepoURL: repo, Lease: managedTestLease().Ref}
	value := reflect.ValueOf(&opts).Elem().FieldByName("RunID")
	if value.IsValid() {
		value.SetString("opaque/label is not a path")
	}
	ws, err := p.Provision(context.Background(), opts)
	if err != nil {
		t.Fatalf("taskless managed v3 provisioning refused: %v", err)
	}
	defer func() {
		if err := p.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	}()
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["version"] != float64(WorktreeRecordVersion) || wire["run_id"] != "opaque/label is not a path" || wire["task_id"] != "" {
		t.Fatalf("v3 taskless identity not preserved: %s", data)
	}
}

// This frozen v2 discriminator and closed DTO model the parent's old reader.
// It deliberately does not use WorktreeRecordVersion or the new record DTO.
func oldV2Decode(data []byte) (worktreeRecordV2, error) {
	var record worktreeRecordV2
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return record, err
	}
	if record.Version != 2 || record.TaskID == "" {
		return record, errors.New("unsupported old record")
	}
	return record, nil
}
func TestWorktreeRecordV3CompatibilityAndEquality(t *testing.T) {
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "opaque/run label", TaskID: "association", RepoURL: repo, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	}()
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if record.RunID != ws.RunID || record.Version != WorktreeRecordVersion {
		t.Fatal("v3 label missing")
	}
	if err = writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	again, err := readWorktreeRecord(path)
	if err != nil || !record.Equal(again) {
		t.Fatal("v3 round trip:", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = oldV2Decode(data); err == nil {
		t.Fatal("old reader accepted v3")
	}
	ws.RunID = "changed"
	if err = ValidateWorkspaceReadiness(t.Context(), ws, managedTestLease().Ref, true); err == nil {
		t.Fatal("readiness ignored run identity")
	}
	ws.RunID = record.RunID
	ws.ManagedIdentity.RunID = "changed"
	if _, err = CaptureWorkspaceResult(t.Context(), ws, managedTestLease().Ref); err == nil {
		t.Fatal("result ignored run identity")
	}
	ws.ManagedIdentity.RunID = record.RunID
	old := *record
	old.Version = 2
	old.ExternalEffect = nil
	old.RunID = ""
	if err = writeWorktreeRecord(path, old); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = oldV2Decode(data); err != nil {
		t.Fatal("old reader rejected exact v2:", err)
	}
	legacy, err := readWorktreeRecord(path)
	if err != nil || legacy.RunID != "" {
		t.Fatal("v2 identity inferred:", err)
	}
	if _, ok := legacy.LeaseReference(); !ok {
		t.Fatal("v2 lost its lease reference")
	}
	if err = writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeRecordV3RequiresRunLabel(t *testing.T) {
	if err := writeWorktreeRecord(filepath.Join(t.TempDir(), "record.json"), WorktreeRecord{Version: 3}); err == nil {
		t.Fatal("v3 writer accepted empty run label")
	}
	p, repo, _ := managedWorktreeFixture(t)
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "label", RepoURL: repo, Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	recordRoot, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := recordRoot.Close(); err != nil {
			t.Error(err)
		}
	}()
	writeRecord := func(data []byte) error {
		file, err := recordRoot.OpenFile(worktreeRecordFileName, os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		return errors.Join(writeErr, file.Close())
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := writeRecord(original); err != nil {
			t.Error(err)
			return
		}
		if err := p.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	}()
	var wire map[string]any
	if err := json.Unmarshal(original, &wire); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"", "   "} {
		wire["run_id"] = label
		data, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeRecord(data); err != nil {
			t.Fatal(err)
		}
		if _, err := readWorktreeRecord(path); err == nil {
			t.Fatal("v3 accepted an empty run label")
		}
	}
	wire["version"] = 2
	wire["task_id"] = "association"
	wire["run_id"] = "cannot extend v2"
	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(data); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorktreeRecord(path); err == nil {
		t.Fatal("closed v2 accepted run_id")
	}
}
