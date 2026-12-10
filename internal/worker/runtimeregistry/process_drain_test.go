package runtimeregistry

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/redaction"
)

func TestRuntimeEntryWireKeysArePinned(t *testing.T) {
	e := sampleEntry()
	e.LastLeaseLoss = &LeaseLossRecord{}
	e.LastProcessDrain = &public.WorkerProcessDrainStatus{}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"cwd", "exe", "last_lease_loss", "last_process_drain", "log_path", "mode", "pid", "project_root", "schema_version", "started_at", "worker_id"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("runtime keys %v want %v", keys, want)
	}
	field, _ := reflect.TypeFor[Entry]().FieldByName("LastProcessDrain")
	if field.Type != reflect.TypeFor[*public.WorkerProcessDrainStatus]() || field.Tag.Get("json") != "last_process_drain,omitempty" {
		t.Fatal("diagnostic field contract changed")
	}
}
func TestProcessDrainMarkerIdentityAndReopen(t *testing.T) {
	r, _ := newTestRegistry(t)
	e := sampleEntry()
	if err := r.Write(e); err != nil {
		t.Fatal(err)
	}
	d := public.WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", ExecutionID: "execution", LeaseID: "fingerprint", State: "legacy_unproven_settle", ObservedAt: time.Now().UTC(), Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	if err := r.RecordProcessDrain(e, d); err != nil {
		t.Fatal(err)
	}
	got, err := r.Read(e.WorkerID)
	if err != nil || got.LastProcessDrain == nil {
		t.Fatalf("marker lost: %v", err)
	}
	changed := e
	changed.PID++
	if err := r.RecordProcessDrain(changed, d); err == nil {
		t.Fatal("replacement process overwrote marker")
	}
}

func TestProcessDrainOriginalMetadataBeforeWrite(t *testing.T) {
	const secret = "drain\ncredential"
	t.Setenv("WEFT_API_TOKEN", secret)
	r, _ := newTestRegistry(t)
	e := sampleEntry()
	if err := r.Write(e); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(r.entryPath(e.WorkerID))
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	r.ObserveWrite = func(string, []byte) { writes++ }
	status := public.WorkerProcessDrainStatus{Provider: secret, TaskID: "task", ExecutionID: "execution", LeaseID: "fingerprint", State: "legacy_unproven_settle", ObservedAt: time.Now().UTC(), Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	err = r.RecordProcessDrain(e, status)
	var unsafe *redaction.UnsafeGeneratedOutputError
	if !errors.As(err, &unsafe) || writes != 0 {
		t.Fatalf("original drain metadata crossed write boundary: err=%v writes=%d", err, writes)
	}
	after, err := os.ReadFile(r.entryPath(e.WorkerID))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("registry changed on metadata refusal")
	}
	if _, err := os.Stat(r.entryPath(e.WorkerID) + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temporary registry write on refusal")
	}
}

func TestEntryRejectsInvalidProcessDrainBeforeCreatingLock(t *testing.T) {
	dir := t.TempDir() + "/absent"
	r, err := NewAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := sampleEntry()
	e.LastProcessDrain = &public.WorkerProcessDrainStatus{Provider: "provider", State: "invalid", ObservedAt: time.Now().UTC()}
	if err := r.Write(e); err == nil {
		t.Fatal("invalid drain marker accepted")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("invalid drain marker reached creating lock")
	}
}
