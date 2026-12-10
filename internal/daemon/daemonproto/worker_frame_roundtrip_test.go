package daemonproto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestAllWorkerRunFramesDeriveVersion(t *testing.T) {
	run := contractLease().Run
	run.ProviderAdmissionKey = "accepted-key"
	for _, typ := range workerFrameTypes() {
		t.Run(typ.Name(), func(t *testing.T) {
			value := reflect.New(typ).Elem()
			for _, field := range reflect.VisibleFields(typ) {
				target := value.FieldByIndex(field.Index)
				if target.Kind() == reflect.String {
					target.SetString("payload-marker")
				}
				if target.Kind() == reflect.Int {
					target.SetInt(1)
				}
			}
			target := value.FieldByName("Run")
			if target.Kind() == reflect.Pointer {
				target.Set(reflect.ValueOf(&run))
			} else {
				target.Set(reflect.ValueOf(run))
			}
			if field := value.FieldByName("Lease"); field.IsValid() {
				if field.Kind() == reflect.Pointer {
					field.Set(reflect.ValueOf(&run.Lease))
				} else {
					field.Set(reflect.ValueOf(run.Lease))
				}
			}
			raw, err := json.Marshal(value.Interface())
			if err != nil {
				t.Fatal(err)
			}
			decoded := reflect.New(typ)
			if err = DecodeParams(raw, decoded.Interface(), "frame audit"); err != nil {
				t.Fatal("encoded frame refused", err)
			}
			if got := decoded.Elem().FieldByName("RunContractVersion").Int(); got != 2 {
				t.Fatal("key-bearing frame retained incorrect version", got)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for _, field := range reflect.VisibleFields(typ) {
				parts := strings.Split(field.Tag.Get("json"), ",")
				key := parts[0]
				if key == "" || key == "-" || field.Name == "RunContractVersion" {
					continue
				}
				before := value.FieldByIndex(field.Index)
				actual, present := fields[key]
				if !present && strings.Contains(field.Tag.Get("json"), "omitempty") && before.IsZero() {
					continue
				}
				expected, e := json.Marshal(before.Interface())
				if e != nil {
					t.Fatal(e)
				}
				if !present || string(expected) != string(actual) {
					t.Errorf("embedding changed or swallowed payload field %s: got %s want %s", field.Name, actual, expected)
				}
			}
			bad := strings.Replace(string(raw), `"run_contract_version":2`, `"run_contract_version":1`, 1)
			if DecodeParams([]byte(bad), reflect.New(typ).Interface(), "frame audit") == nil {
				t.Fatal("raw v1 frame accepted a provider key")
			}
			runV1 := run
			runV1.ProviderAdmissionKey = ""
			if target.Kind() == reflect.Pointer {
				target.Set(reflect.ValueOf(&runV1))
			} else {
				target.Set(reflect.ValueOf(runV1))
			}
			raw, err = json.Marshal(value.Interface())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "provider_admission_key") {
				t.Fatal("keyless acquisition was enriched")
			}
			if err = DecodeParams(raw, reflect.New(typ).Interface(), "frame audit"); err != nil {
				t.Fatal("v1 representation refused", err)
			}
		})
	}
}
func TestNestedWorkerFramesRefuseOriginalV1Framing(t *testing.T) {
	t.Run("run_state", func(t *testing.T) {
		p, _ := poolStateParams(t)
		p.Run.ProviderAdmissionKey = "accepted-key"
		root := t.TempDir()
		dir, err := executor.RetainedSessionDirectory(root, p.Run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		c := public.PoolStateContext(executor.RunStateContext{ScopeID: root, Subject: executor.RunStateSubject{Owner: "owner", Store: "store"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{Name: "flow", SHA256: "digest"}, ExecutionID: p.ExecutionID, Run: *p.Run, SessionDirectory: dir})
		raw, err := json.Marshal(public.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: "context", Context: &c})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = public.DecodeWorkerRunStateResult(raw, p); err != nil {
			t.Fatal("positive context refused", err)
		}
		var outer map[string]json.RawMessage
		if err = json.Unmarshal(raw, &outer); err != nil {
			t.Fatal(err)
		}
		var nested map[string]json.RawMessage
		if err = json.Unmarshal(outer["context"], &nested); err != nil {
			t.Fatal(err)
		}
		nested["run_contract_version"] = json.RawMessage(`1`)
		outer["context"], err = json.Marshal(nested)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = json.Marshal(outer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = public.DecodeWorkerRunStateResult(raw, p); err == nil {
			t.Fatal("nested context accepted v1 key framing")
		}
	})
	t.Run("artifact_inspection", func(t *testing.T) {
		frame, request := poolArtifactFixture(t)
		run := frame["run_binding"].(executor.RunBinding)
		run.ProviderAdmissionKey = "accepted-key"
		frame["run_binding"] = run
		frame["run_contract_version"] = 2
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := DecodeWorkerArtifactParams(raw)
		if err != nil {
			t.Fatal(err)
		}
		result := WorkerArtifactResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Refusal: "ARTIFACT_REVISION_CONFLICT"}
		raw, err = json.Marshal(WorkerArtifactInspectResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Found: true, Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = DecodeWorkerArtifactInspectResult(raw, p, request); err != nil {
			t.Fatal("positive inspection refused", err)
		}
		var outer map[string]json.RawMessage
		if err = json.Unmarshal(raw, &outer); err != nil {
			t.Fatal(err)
		}
		var nested map[string]json.RawMessage
		if err = json.Unmarshal(outer["result"], &nested); err != nil {
			t.Fatal(err)
		}
		nested["run_contract_version"] = json.RawMessage(`1`)
		outer["result"], err = json.Marshal(nested)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = json.Marshal(outer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = DecodeWorkerArtifactInspectResult(raw, p, request); err == nil {
			t.Fatal("re-encoding repaired malformed nested inspection")
		}
	})
}
