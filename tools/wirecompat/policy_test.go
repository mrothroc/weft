package wirecompat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeclaredBreak(t *testing.T) {
	const version = "v0.3.20"
	const current = "v0.3.21"
	for _, tc := range []struct{ name, path, raw string }{
		{command, "$.gate.ci_probe", `{"gate":{"ci_probe":"private"}}`},
		{worker, "$.record.ci_probe", `{"record":{"task_id":"task","ci_probe":"private"}}`},
		{response, "$.ci_probe", `{"gate_name":"fixture","passed":true,"ci_probe":"private"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := declaration{version, tc.name, tc.path, "unknown_field", "needed", "upgrade reader"}
			raw := []byte(tc.raw)
			check := func(rows exceptions, raw []byte) error {
				return rows.check(tc.name, raw, func(d declaration) {
					if d != row {
						t.Fatal("wrong exception")
					}
				})
			}
			err := check(nil, raw)
			if err == nil || !strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), "private") ||
				(tc.name != response && !strings.Contains(err.Error(), "GateEvaluationRecord")) {
				t.Fatalf("wrong refusal: %v", err)
			}
			data, err := json.Marshal(policy{current, []declaration{row}})
			if err != nil {
				t.Fatal(err)
			}
			load := func() exceptions {
				rows, err := readPolicy(data, current, version)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			rows := load()
			// The deliberately incomplete ad hoc record must still fail required presence.
			err = check(rows, raw)
			if len(rows) != 0 || (err != nil) != (tc.name == command) {
				t.Fatalf("residual check: %v, rows %d", err, len(rows))
			}
			second := strings.Replace(tc.raw, `"ci_probe":`, `"another":true,"ci_probe":`, 1)
			if err := check(load(), []byte(second)); err == nil || !strings.Contains(err.Error(), "another") {
				t.Fatalf("masked second field: %v", err)
			}
		})
	}
}

func TestInvalidPolicy(t *testing.T) {
	good := declaration{"v0.3.20", command, "$.gate.field", "unknown_field", "needed", "upgrade"}
	for _, change := range []func(*declaration){
		func(d *declaration) { d.Path = "$.gate.*" },
		func(d *declaration) { d.Rule = "field_case" },
		func(d *declaration) { d.Record = "all" },
		func(d *declaration) { d.Decoder = "v0.3.16" },
		func(d *declaration) { d.Reason = " " },
		func(d *declaration) { d.Upgrade = "" },
		nil,
	} {
		bad := good
		entries := []declaration{good, bad}
		if change != nil {
			change(&bad)
			entries = []declaration{bad}
		}
		data, err := json.Marshal(policy{"v0.3.21", entries})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readPolicy(data, "v0.3.21", "v0.3.20"); err == nil {
			t.Errorf("accepted invalid entry %+v", bad)
		}
	}
}

func TestNonFieldRefusals(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{worker, `{"record":{"task_id":"t"},"run_contract_version":2}`},
		{response, `{"gate_name":"fixture","passed":"true"}`},
		{response, `{"gate_name":"fixture","passed":true,"passed":false}`},
		{command, `{"gate":{"task_id":"t"}}`},
	} {
		if err := decode(tc.name, []byte(tc.raw)); err == nil {
			t.Errorf("%s accepted invalid fixture", tc.name)
		}
	}
}
