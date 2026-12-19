package queuepayload

import (
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Spec is the shared on-disk envelope validated before queue admission.
type Spec = queuepayloadspec.Spec

func EncodeQueuePayload(spec Spec) (json.RawMessage, error) { return queuepayloadspec.Encode(spec) }

// DecodeQueueLease hydrates a raw storage lease into the executor contract.
func DecodeQueueLease(rec *sqlite.QueueLeaseRecord) (*executor.TaskLease, error) {
	if rec == nil {
		return nil, errors.New("decode queue lease: nil record")
	}
	if err := rec.Run.Validate(); err != nil {
		return nil, err
	}
	if rec.Run.Lease != (executor.LeaseRef{Token: rec.LeaseToken, Generation: rec.LeaseGeneration}) {
		return nil, executor.ErrInvalidRunBinding
	}
	var payload Spec
	if err := json.Unmarshal(rec.RawPayload, &payload); err != nil {
		var envelope struct {
			Workflow json.RawMessage       `json:"workflow"`
			Contract executor.TaskContract `json:"contract"`
		}
		if json.Unmarshal(rec.RawPayload, &envelope) == nil && (envelope.Workflow != nil || envelope.Contract.ExecutionSettingsVersion == executor.StageOverridesVersion) {
			return nil, err
		}
		return &executor.TaskLease{
			Run:             rec.Run,
			LeaseToken:      rec.LeaseToken,
			LeaseGeneration: rec.LeaseGeneration,
			TaskID:          rec.TaskID,
			TaskSpec:        append(json.RawMessage(nil), rec.RawPayload...),
			LeaseTimeout:    rec.LeaseTimeout,
		}, nil
	}
	if len(payload.TaskSpec) == 0 {
		payload.TaskSpec = append(json.RawMessage(nil), rec.RawPayload...)
	}

	return &executor.TaskLease{
		Run:             rec.Run,
		LeaseToken:      rec.LeaseToken,
		LeaseGeneration: rec.LeaseGeneration,
		TaskID:          rec.TaskID,
		TaskSpec:        append(json.RawMessage(nil), payload.TaskSpec...),
		Contract:        payload.Contract,
		LeaseTimeout:    rec.LeaseTimeout,
		RequiredEngine:  payload.RequiredEngine,
		Workflow:        payload.Workflow,
	}, nil
}
