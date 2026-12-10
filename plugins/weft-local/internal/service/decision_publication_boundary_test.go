package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDecisionPublicationAuthorityBoundary(t *testing.T) {
	raw, err := os.ReadFile("../../../../core/plugin/daemonproto/conformancetest/testdata/outside_decision/publish_request.json")
	if err != nil {
		t.Fatal(err)
	}
	control, err := daemonproto.DecodeOutsideDecisionPublishParams(raw)
	if err != nil {
		t.Fatal("valid wire control", err)
	}
	for _, arm := range []string{"unknown", "adhoc-without-arm", "worker-with-adhoc-arm"} {
		t.Run(arm, func(t *testing.T) {
			p := control
			switch arm {
			case "unknown":
				p.Authority.Kind = "unknown"
			case "adhoc-without-arm":
				p.Authority = daemonproto.OutsideDecisionAuthority{Kind: "adhoc"}
			case "worker-with-adhoc-arm":
				p.Authority.Adhoc = &daemonproto.OutsideDecisionAdhocAuthority{}
			}
			input, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			_, err = daemonproto.DecodeOutsideDecisionRequest(daemonproto.MethodOutsideDecisionPublish, input)
			requirePublicationProtocolError(t, err, daemonproto.CodeInvalidParams)
			calls := 0
			// An absent store and authority are intentional: no effect dependency may
			// be reached, including service construction, for a malformed union.
			b := &DecisionPublicationBackend{Tasks: func(storage.Store) *TaskService {
				calls++
				t.Fatal("invalid authority reached service factory")
				return nil
			}}
			_, err = b.Publish(t.Context(), p)
			requirePublicationProtocolError(t, err, daemonproto.CodeInvalidParams)
			if calls != 0 {
				t.Fatal("invalid authority reached effect dependencies")
			}
		})
	}
}

type publicationBareStore struct{ storage.Store }
type publicationPauseOnlyStore struct {
	storage.Store
	storage.EscalationPauseStore
}
type publicationRepositoryOnlyStore struct {
	storage.Store
	storage.DecisionRepository
}

func TestDecisionPublicationTransactionCapabilities(t *testing.T) {
	for _, fixture := range []struct {
		name  string
		store storage.Store
	}{{"neither", publicationBareStore{}}, {"pause-only", publicationPauseOnlyStore{}}, {"repository-only", publicationRepositoryOnlyStore{}}} {
		t.Run(fixture.name, func(t *testing.T) {
			calls := 0
			b := &DecisionPublicationBackend{Tasks: func(tx storage.Store) *TaskService { calls++; return NewTaskService(DepsFromFullStore(tx)) }}
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("unsupported transaction panicked: %v", p)
				}
			}()
			err := b.pause(context.Background(), fixture.store, executor.EscalationEvent{TaskID: "subject", Reason: "HUMAN_REVIEW_REQUESTED"})
			requirePublicationProtocolError(t, err, transport.ProtocolCodeInternal)
			if calls != 0 {
				t.Fatal("unsupported transaction reached service factory")
			}
		})
	}
}
func requirePublicationProtocolError(t *testing.T, err error, code string) {
	t.Helper()
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != code {
		t.Fatalf("want %s protocol error, got %v", code, err)
	}
}
