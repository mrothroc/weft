package service

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestDecisionConsumerAcceptedAndSettledRefusals(t *testing.T) {
	for _, settled := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "settled"}[settled], func(t *testing.T) {
			f, p := acceptedNativeDecision(t)
			f.store.DB().SetMaxOpenConns(1)
			if _, err := f.store.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
				t.Fatal(err)
			}
			if settled {
				if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err != nil {
					t.Fatal(err)
				}
			}
			e, err := f.native.GetEscalation(t.Context(), "native-decision")
			if err != nil {
				t.Fatal(err)
			}
			// These reads remain available independently of live effect authority.
			if _, err = f.native.ListAllEscalationsLimited(t.Context(), 0); err != nil {
				t.Fatal(err)
			}
			for _, op := range []struct {
				name string
				call func() error
			}{
				{"resolve", func() error {
					_, err := f.native.ResolveEscalation(t.Context(), e.ID, "overwrite", "operator")
					return err
				}},
				{"edit", func() error {
					edit := *e
					edit.Question = "overwrite"
					_, err := f.native.UpdateEscalation(t.Context(), &edit)
					return err
				}},
				{"delete", func() error { return f.native.DeleteEscalation(t.Context(), e.ID) }},
				{"duplicate-import", func() error { _, err := f.native.InsertEscalation(t.Context(), e); return err }},
			} {
				t.Run(op.name, func(t *testing.T) {
					err := op.call()
					if !errors.Is(err, model.ErrConflict) {
						t.Fatal("missing typed claim refusal", err)
					}
				})
			}
			after, err := f.native.GetEscalation(t.Context(), e.ID)
			if err != nil || !reflect.DeepEqual(e, after) {
				t.Fatal("refused writer changed evidence", after, err)
			}
			// No historical receipt grants a second effect authority to the manual API.
			var _ escalation.EscalationProvider = f.native
		})
	}
}
