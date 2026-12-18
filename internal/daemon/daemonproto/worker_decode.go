package daemonproto

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"encoding/json"
	"unicode/utf8"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// DecodeWorkerRegisterParams decodes the operation's request and requires identity.worker_id.
func DecodeWorkerRegisterParams(raw json.RawMessage) (WorkerRegisterParams, error) {
	var p WorkerRegisterParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerRegisterParams{}, err
	}
	if strings.TrimSpace(p.Identity.WorkerID) == "" {
		return WorkerRegisterParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_register requires identity.worker_id")
	}
	return p, nil
}

// DecodeWorkerAckParams decodes the operation's request and requires lease_token.
func DecodeWorkerAckParams(raw json.RawMessage) (LeaseTokenParams, error) {
	var p LeaseTokenParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return LeaseTokenParams{}, err
	}
	if p.LeaseToken == "" {
		return LeaseTokenParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_ack requires lease_token")
	}
	return p, nil
}

// DecodeWorkerProgressParams decodes the operation's request and requires lease_token.
func DecodeWorkerProgressParams(raw json.RawMessage) (WorkerProgressParams, error) {
	var p WorkerProgressParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerProgressParams{}, err
	}
	if p.LeaseToken == "" {
		return WorkerProgressParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_progress requires lease_token")
	}
	return p, nil
}

// DecodeWorkerOutputParams decodes the operation's request and requires lease_token.
func DecodeWorkerOutputParams(raw json.RawMessage) (WorkerOutputParams, error) {
	var p WorkerOutputParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerOutputParams{}, err
	}
	if p.LeaseToken == "" {
		return WorkerOutputParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_output requires lease_token")
	}
	return p, nil
}

// DecodeWorkerGateEvaluationParams decodes the operation's request and requires record.task_id.
func DecodeWorkerGateEvaluationParams(raw json.RawMessage) (WorkerGateEvaluationParams, error) {
	var p WorkerGateEvaluationParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerGateEvaluationParams{}, err
	}
	if p.Record.TaskID == "" {
		return WorkerGateEvaluationParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_gate_evaluation requires record.task_id")
	}
	if err := p.Validate(); err != nil {
		return WorkerGateEvaluationParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_gate_evaluation record: "+err.Error())
	}
	return p, nil
}

// DecodeWorkerWorkflowStateParams decodes the operation's request and requires lease_token.
func DecodeWorkerWorkflowStateParams(raw json.RawMessage) (BoundWorkerWorkflowStateParams, error) {
	var p BoundWorkerWorkflowStateParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return BoundWorkerWorkflowStateParams{}, err
	}
	if p.LeaseToken == "" {
		return BoundWorkerWorkflowStateParams{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_workflow_state requires lease_token")
	}
	return p, nil
}

func DecodeWorkerListParams(raw json.RawMessage) (WorkerListParams, error) {
	var p WorkerListParams
	err := DecodeParams(raw, &p, "worker list")
	if err != nil {
		return p, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil && len(raw) != 0 {
		return p, err
	}
	for _, key := range []string{"include_process_drains", "include_process_recovery"} {
		if value, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return p, daemonproto.Error(daemonproto.CodeInvalidParams, "null listing opt-in")
		}
	}
	if p.IncludeProcessRecovery && !p.IncludeProcessDrains {
		return p, daemonproto.Error(daemonproto.CodeInvalidParams, "recovery listing requires process drains")
	}
	return p, nil
}

// workerListMember retains ordered original members. Rebuilding an object from
// a map would erase duplicate keys before strict parent validation.
type workerListMember struct {
	key string
	raw json.RawMessage
}

func workerListObject(raw json.RawMessage) ([]workerListMember, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("invalid listing object")
	}
	var members []workerListMember
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, errors.New("invalid listing member")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		members = append(members, workerListMember{key: name, raw: value})
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("invalid listing suffix")
	}
	return members, nil
}

func marshalWorkerListObject(members []workerListMember) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range members {
		if i != 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(m.key) // A parsed JSON string cannot fail to marshal.
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.raw)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func workerListArray(raw json.RawMessage) ([]json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, errors.New("invalid listing array")
	}
	var values []json.RawMessage
	err := json.Unmarshal(raw, &values)
	return values, err
}

// partitionWorkerList removes only the raw status elements before applying the
// existing complete parent schema. Parent key spelling and duplicates survive;
// every original status subtree is separately decoded without normalization.
func partitionWorkerList(raw json.RawMessage, opted bool) (json.RawMessage, [][]json.RawMessage, error) {
	members, err := workerListObject(raw)
	if err != nil {
		return nil, nil, err
	}
	var statuses [][]json.RawMessage
	for i, m := range members {
		if !opted && m.key == "observed_at" {
			return nil, nil, errors.New("unsolicited listing observation")
		}
		if m.key != "workers" {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(m.raw), []byte("null")) {
			continue
		}
		workers, err := workerListArray(m.raw)
		if err != nil {
			return nil, nil, err
		}
		statuses = make([][]json.RawMessage, len(workers))
		for j, worker := range workers {
			fields, err := workerListObject(worker)
			if err != nil {
				return nil, nil, err
			}
			for k, f := range fields {
				if !opted && (f.key == "process_drain_mode" || f.key == "process_drains") {
					return nil, nil, errors.New("unsolicited process-drain detail")
				}
				if f.key != "process_drains" {
					continue
				}
				statuses[j], err = workerListArray(f.raw)
				if err != nil {
					return nil, nil, err
				}
				fields[k].raw = json.RawMessage("[]")
			}
			workers[j] = marshalWorkerListObject(fields)
		}
		// RawMessage elements marshal verbatim and came from valid JSON objects.
		members[i].raw, err = json.Marshal(workers)
		if err != nil {
			return nil, nil, err
		}
	}
	return marshalWorkerListObject(members), statuses, nil
}

// workerListResponseError retains decoder evidence without rendering any
// arbitrary provider field name, value, error text or bearer material.
type workerListResponseError struct{ cause error }

func (e *workerListResponseError) Error() string {
	return "provider returned an invalid process-drain listing"
}
func (e *workerListResponseError) Unwrap() error { return e.cause }

func providerClaimsHostDiagnostic(raw json.RawMessage) bool {
	members, err := workerListObject(raw)
	if err != nil {
		return false
	}
	for _, m := range members {
		if m.key != "state" {
			continue
		}
		var state string
		if json.Unmarshal(m.raw, &state) == nil && state == "invalid_entry" {
			return true
		}
	}
	return false
}

// DecodeWorkerListResult strictly validates the parent response and each raw
// process-drain entry independently. invalid_entry is HOST-produced only:
// providers cannot manufacture normalized host diagnostics.
func DecodeWorkerListResult(raw json.RawMessage, opted bool) (WorkerListResult, error) {
	return decodeWorkerListResult(raw, opted, false)
}

func decodeWorkerListResult(raw json.RawMessage, opted, recovery bool) (WorkerListResult, error) {
	var p WorkerListResult
	if !opted && (len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))) {
		return p, nil
	}
	fail := func(err error) (WorkerListResult, error) {
		return WorkerListResult{}, &workerListResponseError{cause: err}
	}
	if len(raw) > jsonstrict.OpenMaxBytes || !utf8.Valid(raw) {
		return fail(errors.New("invalid listing encoding or size"))
	}
	parent, statuses, err := partitionWorkerList(raw, opted)
	if err != nil {
		return fail(err)
	}
	if err := jsonstrict.Decode(parent, &p, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return fail(err)
	}
	if opted && (p.Workers == nil || p.ObservedAt == nil || p.ObservedAt.IsZero()) {
		return fail(errors.New("missing listing snapshot"))
	}
	for i, w := range p.Workers {
		if w.WorkerID == "" {
			return fail(errors.New("missing worker identity"))
		}
		if !opted {
			continue
		}
		if w.ProcessDrainMode != "hold_v1" {
			return fail(errors.New("missing process-drain mode"))
		}
		for j, rawStatus := range statuses[i] {
			if providerClaimsHostDiagnostic(rawStatus) {
				return fail(errors.New("provider emitted a host-only diagnostic"))
			}
			status, err := daemonproto.DecodeWorkerProcessDrainStatus(rawStatus)
			if err == nil && !recovery && (status.Recovery != nil || status.PendingCensusID != "") {
				err = errors.New("unsolicited process recovery detail")
			}
			if err != nil {
				index := uint64(j)
				status = daemonproto.WorkerProcessDrainStatus{
					Provider: "unavailable", State: "invalid_entry", ObservedAt: *p.ObservedAt,
					ExecutionCorrelation: "unavailable", EntryError: "invalid_process_drain_entry", EntryIndex: &index,
				}
			}
			p.Workers[i].ProcessDrains = append(p.Workers[i].ProcessDrains, status)
		}
	}
	return p, nil
}

// ValidateRaw rejects an explicit null dispute_acknowledgements member, which
// strict decoding otherwise conflates with an absent slice.
func (p *WorkerGateEvaluationParams) ValidateRaw(raw json.RawMessage) error {
	return rejectNullDisputeAcknowledgements(raw)
}

func rejectNullDisputeAcknowledgements(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var top struct {
		Record json.RawMessage `json:"record"`
	}
	if json.Unmarshal(trimmed, &top) != nil || len(top.Record) == 0 {
		return nil
	}
	var record map[string]json.RawMessage
	if json.Unmarshal(top.Record, &record) != nil {
		return nil
	}
	if value, ok := record["dispute_acknowledgements"]; ok && string(bytes.TrimSpace(value)) == "null" {
		return errors.New("dispute_acknowledgements must be an array")
	}
	return nil
}
