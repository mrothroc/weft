package dispatch_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

// Absent future fields stay absent; assertions observe the production result.
func admissionProbeInput(key string) dispatch.EnqueueInput {
	input := dispatch.EnqueueInput{TaskID: "task", Prompt: "work", Executor: "engine"}
	field := reflect.ValueOf(&input).Elem().FieldByName("AdmissionKey")
	if field.IsValid() && field.Kind() == reflect.String && field.CanSet() {
		field.SetString(key)
	}
	return input
}

func TestPoolRunIdentityReproduction_AdmissionMintsRunID(t *testing.T) {
	s, c := newService(t)
	p, err := s.PrepareEnqueue(t.Context(), admissionProbeInput("mint-key"), dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if _, err := p.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 || c.requests[0].TaskID != "task" {
		t.Fatalf("positive control: submitted requests=%v", c.requests)
	}
	raw, err := json.Marshal(c.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Run struct {
			ID string `json:"run_id"`
		} `json:"run_admission"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Run.ID == "" {
		t.Fatal("pool enqueue submitted no run_admission.run_id: dispatch admission minted no resolved run identity")
	}
	if wire.Run.ID == c.requests[0].TaskID {
		t.Fatal("pool enqueue used its task association as run identity")
	}
}

func TestPoolRunIdentityReproduction_AdmissionKeyReusesRun(t *testing.T) {
	s, _ := newService(t)
	input := admissionProbeInput("replay-key")
	first, err := s.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer first.FinalizeSession(t.Context())
	second, err := s.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.FinalizeSession(t.Context())
	// Read only strings, without unsafe access or naming a not-yet-added type.
	runID := func(prepared *dispatch.PreparedEnqueue) string {
		run := reflect.ValueOf(prepared).Elem().FieldByName("request").FieldByName("Run")
		if !run.IsValid() || run.Kind() != reflect.Struct {
			return ""
		}
		id := run.FieldByName("RunID")
		if !id.IsValid() || id.Kind() != reflect.String {
			return ""
		}
		return id.String()
	}
	a, b := runID(first), runID(second)
	if a == "" || b == "" || a != b {
		t.Fatalf("same pool admission key did not resolve one reusable run: first=%q replay=%q", a, b)
	}
}

func TestPoolRunIdentityReproduction_GeneratedAdmissionKeyReturned(t *testing.T) {
	s, _ := newService(t)
	p, err := s.PrepareEnqueue(t.Context(), admissionProbeInput(""), dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	outcome, err := p.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(outcome)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Key string `json:"admission_key"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Key == "" {
		t.Fatal("pool enqueue with an omitted key returned no generated admission_key")
	}
}
