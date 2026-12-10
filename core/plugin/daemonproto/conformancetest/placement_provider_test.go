package conformancetest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	p "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestPlacementProviderConformance(t *testing.T) {
	RunPlacementProvider(t, referencePlacementProvider)
}

func referencePlacementProvider(t *testing.T, name string, refusal error) PlacementProviderFixture {
	descriptor := p.PlacementProviderContractResult{Placement: name, Contract: p.PlacementProviderContractV1, RunContractVersion: 1, WorkerRunContractVersion: 2, ExecutionSettingsVersion: 1, RunStateVersion: 1, ManagedWorkspace: true, DelegatedGatesVersion: 1, DedupNamespaceID: "namespace", ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}
	var effects PlacementProviderEffects
	var acceptance p.EnqueueResult
	var request p.PlacementEnqueueRequest
	var params p.EnqueueParams
	var receipt p.WorkspaceUploadReceipt
	var settled bool
	return PlacementProviderFixture{
		Resolve: func(placement string) error {
			var provider *p.PlacementProviderRefusalError
			if placement != name {
				return &p.UnregisteredPlacementError{Placement: placement}
			}
			if errors.As(refusal, &provider) {
				return nil
			}
			return refusal
		},
		Effects: func() PlacementProviderEffects { return effects },
		Settle: func(_ context.Context, accepted p.PlacementTerminalReceiptParams) error {
			if effects.Uploads != 1 || accepted.AdmissionKey != acceptance.AdmissionKey || accepted.RunAdmission.RunID != acceptance.RunAdmission.RunID {
				return errors.New("settlement requires staged workspace")
			}
			settled = true
			return nil
		},
		Call: func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			switch method {
			case p.MethodPlacementProviderContract:
				if _, err := p.DecodePlacementProviderContractParams(raw); err != nil {
					return nil, err
				}
				return placementJSON(t, descriptor), nil
			case p.MethodEnqueue:
				in, body, err := p.DecodePlacementEnqueueParams(raw, descriptor)
				if err != nil {
					return nil, err
				}
				if refusal != nil {
					encoded, err := p.EncodePlacementError(refusal)
					if err != nil {
						return nil, err
					}
					response := placementJSON(t, transport.Response{Type: transport.TypeResponse, RequestID: "test-request", Error: encoded})
					encoded.CaptureResponseErrorWire(response, "test-request")
					typed, err := p.DecodePlacementProviderRefusal(encoded, name)
					if err != nil {
						return nil, err
					}
					return nil, typed
				}
				if effects.Admissions != 0 {
					if params.RequestDigest != in.RequestDigest || request.AdmissionKey != body.AdmissionKey {
						return nil, errors.New("admission conflict")
					}
					return placementJSON(t, acceptance), nil
				}
				params, request = in, body
				acceptance = p.EnqueueResult{RunContractVersion: 1, RunAdmission: body.Run, AdmissionKey: body.AdmissionKey, DedupNamespaceID: descriptor.DedupNamespaceID, Status: "accepted"}
				effects.Admissions++
				return placementJSON(t, acceptance), nil
			case p.MethodPlacementUploadWorkspace:
				upload, err := p.DecodeWorkspaceUploadRequest(raw, acceptance, request, params.RequestDigest, "source-frozen")
				if err != nil {
					return nil, err
				}
				if effects.Uploads == 0 {
					receipt = p.WorkspaceUploadReceipt{WorkspaceUploadRequest: upload, WorkspaceUploadResult: p.WorkspaceUploadResult{ArtifactURI: "artifact-id", SHA256: strings.Repeat("a", 64)}}
					effects.Uploads++
				}
				return placementJSON(t, receipt), nil
			case p.MethodPlacementTerminalReceipt:
				expected := p.PlacementTerminalReceiptParams{RunAdmission: acceptance.RunAdmission, AdmissionKey: acceptance.AdmissionKey, DedupNamespaceID: acceptance.DedupNamespaceID}
				input, err := p.DecodePlacementTerminalReceiptParams(raw, expected)
				if err != nil {
					return nil, err
				}
				result := p.PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: input}
				if settled {
					event := executor.RunEvent{SchemaVersion: 1, RunID: input.RunAdmission.RunID, Attempt: 1, EventID: "terminal-event", Producer: "worker", Sequence: 1, LeaseGeneration: "generation", Kind: "terminal_outcome", Timestamp: input.RunAdmission.DispatchedAt, EvidenceLevel: "observed", Durability: "required",
						Payload: json.RawMessage(`{"Kind":"complete","Result":{"success":true},"result_reference":null,"result_absence_reason":"provider_reported"}`)}
					result.Receipt = &executor.EventReceipt{Accepted: true, EventID: event.EventID, Sequence: event.Sequence, Guarantee: "journaled", Event: &event}
					result.ReportedResult = executor.ProviderResultExplicitEmpty
				}
				return placementJSON(t, result), nil
			default:
				return nil, errors.New("unrecognized method")
			}
		},
	}
}
