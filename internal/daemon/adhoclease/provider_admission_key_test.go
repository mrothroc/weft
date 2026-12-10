package adhoclease_test

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestProviderAdmissionKeyAdhocOmitted(t *testing.T) {
	for _, task := range []string{"", "task-fixture"} {
		t.Run(map[bool]string{true: "taskless", false: "task-backed"}[task == ""], func(t *testing.T) {
			f := newFixture(t)
			f.request.TaskRef = task
			g := f.grant(t)
			if err := g.Run.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := executor.RequireProviderAdmissionKey(g.Run); err != nil {
				t.Fatal("ad hoc selection now requires pool key", err)
			}
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			f.store, err = adhoclease.Open(t.Context(), f.config)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.store.CheckReference(t.Context(), g); err != nil {
				t.Fatal("retained host grant not recognized after restart", err)
			}
			raw, err := json.Marshal(g.Run)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["provider_admission_key"]; ok {
				t.Fatal("host binding gained pool key")
			}
		})
	}
}
