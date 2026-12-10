package admissionstore

import (
	"errors"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestCurrentProviderTargetPreservesPreparationOwner(t *testing.T) {
	s, r := publishedPreparation(t)
	if _, err := s.CurrentProviderTarget(t.Context(), r); !errors.Is(err, ErrEffectBusy) {
		t.Fatalf("unopened publication is not uncertainty: %v", err)
	}
	intent, err := s.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := s.RecordProviderHandle(t.Context(), r, intent, epochResponse(t, intent))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := s.CurrentProviderTarget(t.Context(), r)
		if err != nil || got != expected {
			t.Fatalf("cancel read took preparation ownership: got=%+v want=%+v err=%v", got, expected, err)
		}
	}
	// The owner's original acknowledgement remains valid: a target read does not
	// consume an epoch, acquire its effect lock, or rotate its private handle.
	if _, err := s.RecordProviderHandle(t.Context(), r, intent, epochResponse(t, intent)); err != nil {
		t.Fatalf("owner fenced by read: %v", err)
	}
}

func TestSchedulerCancellationReceiptFence(t *testing.T) {
	s, r := publishedPreparation(t)
	intent, err := s.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Kind = "scheduler"
	command := daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(intent.Binding, command)
	if err != nil {
		t.Fatal(err)
	}
	receipt := daemonproto.DispatchLifecycleReceipt{Binding: intent.Binding, Kind: command.Kind, EffectID: "cancel:seal_rejected", CommandDigest: digest}
	for _, control := range []string{"missing_intent", "wrong_generation", "wrong_origin", "wrong_effect", "wrong_digest", "accepted", "historical", "historical_foreign_generation", "historical_foreign_origin", "valid"} {
		t.Run(control, func(t *testing.T) {
			v := Submission{submissionControl: submissionControl{Provider: &providerCandidate{}, Effects: map[string]Effect{"scheduler_cancel": {ID: "cancel", Origin: "scheduler_cancel_v1", Generation: r.ObservedRecoveryGeneration}}}}
			got := receipt
			if strings.HasPrefix(control, "historical") {
				old := v.Effects["scheduler_cancel"]
				if control == "historical_foreign_generation" {
					old.Generation++
				}
				if control == "historical_foreign_origin" {
					old.Origin = "foreign"
				}
				v.Effects["scheduler_cancel:cancel"] = old
				v.Effects["scheduler_cancel"] = Effect{ID: "new-current", Origin: "scheduler_cancel_v1", Generation: r.ObservedRecoveryGeneration}
			}
			switch control {
			case "missing_intent":
				delete(v.Effects, "scheduler_cancel")
			case "wrong_generation":
				e := v.Effects["scheduler_cancel"]
				e.Generation++
				v.Effects["scheduler_cancel"] = e
			case "wrong_origin":
				e := v.Effects["scheduler_cancel"]
				e.Origin = "foreign"
				v.Effects["scheduler_cancel"] = e
			case "wrong_effect":
				got.EffectID = "foreign:seal_rejected"
			case "wrong_digest":
				got.CommandDigest = "foreign"
			case "accepted":
				v.Provider.AcceptedReceipt = &daemonproto.DispatchLifecycleReceipt{}
			}
			_, err := schedulerCancellationEffect(r, &v, got)
			if control == "valid" || control == "historical" {
				if err != nil || !v.Sealed || v.Outcome != "rejected" {
					t.Fatalf("valid cancel not adopted: %v", err)
				}
			} else if !errors.Is(err, ErrConflict) {
				t.Fatalf("uncorrelated cancel adopted: %v", err)
			}
		})
	}
}
