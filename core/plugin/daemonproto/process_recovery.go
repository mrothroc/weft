package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const (
	ProcessDrainRecoveryVersion                 = 1
	CapabilityProcessDrainRecovery              = "execution:process-drain-recovery-v1"
	MethodWorkerProcessRecord                   = "worker_process_record"
	MethodWorkerProcessRecoveryApply            = "worker_process_recovery_apply"
	ErrorKindProcessDrainRequired               = "process_drain_required"
	ErrorKindProcessRecoveryOriginMismatch      = "process_recovery_origin_mismatch"
	ErrorKindProcessRecoveryOriginCaptureFailed = "process_recovery_origin_capture_failed"
	ErrorKindProcessRecoveryOriginUnverifiable  = "process_recovery_origin_unverifiable"
	ErrorKindProcessRecordFailed                = "process_record_failed"
	ErrorKindProcessRecoveryApplyFailed         = "process_recovery_apply_failed"
	ErrorKindProcessRecoveryReceiptNotFound     = "process_recovery_receipt_not_found"
)

// ProcessHostDerivationDarwinBootSessionUUID identifies the Darwin per-boot UUID derivation.
const ProcessHostDerivationDarwinBootSessionUUID = 2

type ProcessHostIdentity struct {
	ScopeID string `json:"scope_id"`
	BootID  string `json:"boot_id"`
	// Zero represents the original derivation, encoded without the optional member.
	DerivationVersion int `json:"derivation_version,omitempty"`
}

type ProcessLaunchRecord struct {
	Nonce       string                    `json:"nonce"`
	Phase       string                    `json:"phase"`
	Evidence    *execproc.ProcessEvidence `json:"evidence,omitempty"`
	Uncertainty string                    `json:"uncertainty,omitempty"`
	OutageCount *uint64                   `json:"outage_count,omitempty"`
}

type WorkerProcessRecordParams struct {
	Version int                   `json:"version"`
	Binding executor.LeaseBinding `json:"binding"`
	Host    ProcessHostIdentity   `json:"host"`
	Record  ProcessLaunchRecord   `json:"record"`
}

type WorkerProcessRecordResult struct {
	Nonce         string `json:"nonce"`
	Phase         string `json:"phase"`
	PayloadDigest string `json:"payload_digest"`
	Replayed      bool   `json:"replayed"`
}

type ProcessRecoveryRecord struct {
	Version  int                   `json:"version"`
	Host     ProcessHostIdentity   `json:"host"`
	Launches []ProcessLaunchRecord `json:"launches"`
	Digest   string                `json:"digest"`
}

type WorkerProcessRecoveryApplyParams struct {
	Version              int                    `json:"version"`
	Action               string                 `json:"action"`
	HoldID               string                 `json:"hold_id"`
	ExpectedHoldRevision uint64                 `json:"expected_hold_revision"`
	OperationID          string                 `json:"operation_id"`
	RecoveryDigest       string                 `json:"recovery_digest,omitempty"`
	Host                 ProcessHostIdentity    `json:"host"`
	CensusID             string                 `json:"census_id,omitempty"`
	Observation          *ProcessRecoveryRecord `json:"observation,omitempty"`
	Drain                *ProcessDrain          `json:"drain,omitempty"`
}

type WorkerProcessRecoveryApplyResult struct {
	Action                string                 `json:"action"`
	OperationID           string                 `json:"operation_id"`
	CensusID              string                 `json:"census_id"`
	HoldID                string                 `json:"hold_id"`
	ExpectedHoldRevision  uint64                 `json:"expected_hold_revision"`
	ResultingHoldRevision uint64                 `json:"resulting_hold_revision"`
	RecoveryDigest        string                 `json:"recovery_digest"`
	State                 string                 `json:"state"`
	ProofDigest           string                 `json:"proof_digest,omitempty"`
	Observation           *ProcessRecoveryRecord `json:"observation,omitempty"`
	Drain                 *ProcessDrain          `json:"drain,omitempty"`
	RecordedAt            time.Time              `json:"recorded_at"`
	QueueEffect           string                 `json:"queue_effect"`
	Replayed              bool                   `json:"replayed"`
}

func recoveryInvalid(reason string) error {
	return errors.New("invalid process recovery: " + reason)
}

func recoveryObject(raw json.RawMessage, out any, required ...string) (map[string]json.RawMessage, error) {
	if err := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, recoveryInvalid("strict JSON")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, recoveryInvalid("object required")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, recoveryInvalid("null member")
		}
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return nil, recoveryInvalid("required member")
		}
	}
	return fields, nil
}

func DecodeProcessHostIdentity(raw json.RawMessage) (ProcessHostIdentity, error) {
	var p ProcessHostIdentity
	fields, err := recoveryObject(raw, &p, "scope_id", "boot_id")
	if err != nil {
		return p, err
	}
	if _, tagged := fields["derivation_version"]; tagged && p.DerivationVersion != ProcessHostDerivationDarwinBootSessionUUID {
		return p, recoveryInvalid("host derivation version")
	}
	if !processHoldDigest(p.ScopeID) || !processHoldDigest(p.BootID) {
		return p, recoveryInvalid("host identity")
	}
	return p, nil
}

func recoveryLeader(e execproc.ProcessEvidence) bool {
	p := e.Leader
	if p.PID <= 1 || p.Group <= 0 || !processHoldLabel(p.Birth) || p.Nonce != e.Nonce {
		return false
	}
	anchor := false
	seen := map[int]bool{}
	for _, row := range e.Owned {
		if row.PID <= 1 || row.Group <= 0 || !processHoldLabel(row.Birth) || row.Nonce != e.Nonce || seen[row.PID] {
			return false
		}
		seen[row.PID] = true
		if row.PID == p.PID {
			if row.Birth != p.Birth || row.Group != p.Group {
				return false
			}
			anchor = true
		}
	}
	return anchor
}

func DecodeProcessLaunchRecord(raw json.RawMessage) (ProcessLaunchRecord, error) {
	var p ProcessLaunchRecord
	fields, err := recoveryObject(raw, &p, "nonce", "phase")
	if err != nil {
		return p, err
	}
	if !processHoldLabel(p.Nonce) {
		return p, recoveryInvalid("launch nonce")
	}
	has := func(key string) bool { _, ok := fields[key]; return ok }
	switch p.Phase {
	case "launch_pending":
		if has("evidence") || has("uncertainty") || has("outage_count") {
			return p, recoveryInvalid("pending members")
		}
	case "running", "finished":
		if p.Evidence == nil || p.Evidence.Nonce != p.Nonce {
			return p, recoveryInvalid("launch evidence nonce")
		}
		e := *p.Evidence
		if p.Phase == "running" {
			if has("uncertainty") || has("outage_count") || e.Joined || e.NotStarted || e.DrainKnown || !recoveryLeader(e) {
				return p, recoveryInvalid("running evidence")
			}
			break
		}
		if !has("uncertainty") || p.OutageCount == nil {
			return p, recoveryInvalid("finished members")
		}
		switch p.Uncertainty {
		case "none":
			if *p.OutageCount != 0 {
				return p, recoveryInvalid("uncertainty count")
			}
		case "snapshot_unavailable":
			if *p.OutageCount == 0 {
				return p, recoveryInvalid("uncertainty count")
			}
		case "sticky":
		default:
			return p, recoveryInvalid("uncertainty class")
		}
		if e.Joined && e.NotStarted || e.NotStarted && (e.Leader.PID != 0 || len(e.Owned) != 0) {
			return p, recoveryInvalid("finished evidence")
		}
		if p.Uncertainty != "sticky" && (!e.Joined && !e.NotStarted || e.Joined && !recoveryLeader(e)) {
			return p, recoveryInvalid("finished evidence")
		}
		if e.DrainKnown {
			d := ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{e}}
			encoded, _ := json.Marshal(d)
			if _, err := DecodeProcessDrain(encoded); err != nil {
				return p, recoveryInvalid("finished proof")
			}
		}
	default:
		return p, recoveryInvalid("launch phase")
	}
	return p, nil
}

func DecodeWorkerProcessRecordParams(raw json.RawMessage) (WorkerProcessRecordParams, error) {
	var p WorkerProcessRecordParams
	fields, err := recoveryObject(raw, &p, "version", "binding", "host", "record")
	if err != nil {
		return p, err
	}
	if p.Version != ProcessDrainRecoveryVersion {
		return p, recoveryInvalid("record version")
	}
	b := p.Binding
	if b.Run.Validate() != nil || !processHoldLabel(b.ExecutionID) || !processHoldLabel(b.TaskID) || b.Lease.Token == "" || b.Lease.Generation == "" || b.Lease != b.Run.Lease {
		return p, recoveryInvalid("record binding")
	}
	if p.Host, err = DecodeProcessHostIdentity(fields["host"]); err != nil {
		return p, err
	}
	p.Record, err = DecodeProcessLaunchRecord(fields["record"])
	return p, err
}

func DecodeWorkerProcessRecordResult(raw json.RawMessage) (WorkerProcessRecordResult, error) {
	var p WorkerProcessRecordResult
	if _, err := recoveryObject(raw, &p, "nonce", "phase", "payload_digest", "replayed"); err != nil {
		return p, err
	}
	if !processHoldLabel(p.Nonce) || !processHoldDigest(p.PayloadDigest) {
		return p, recoveryInvalid("record acknowledgment")
	}
	if p.Phase != "launch_pending" && p.Phase != "running" && p.Phase != "finished" {
		return p, recoveryInvalid("launch phase")
	}
	return p, nil
}

// recoveryDigest uses the shared canonical JSON profile after typed normalization.
func recoveryDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", recoveryInvalid("digest encoding")
	}
	return DispatchRequestDigest(raw)
}

func recoveryEvidence(e execproc.ProcessEvidence) execproc.ProcessEvidence {
	if e.Owned != nil {
		owned := make([]execproc.ProcessIdentity, len(e.Owned))
		copy(owned, e.Owned)
		e.Owned = owned
	}
	sort.Slice(e.Owned, func(i, j int) bool {
		if e.Owned[i].PID != e.Owned[j].PID {
			return e.Owned[i].PID < e.Owned[j].PID
		}
		return e.Owned[i].Birth < e.Owned[j].Birth
	})
	return e
}

func recoveryRecordDigest(p ProcessRecoveryRecord) (string, error) {
	launches := append([]ProcessLaunchRecord{}, p.Launches...)
	for i, launch := range launches {
		if launch.Evidence != nil {
			e := recoveryEvidence(*launch.Evidence)
			launches[i].Evidence = &e
		}
	}
	sort.Slice(launches, func(i, j int) bool { return launches[i].Nonce < launches[j].Nonce })
	return recoveryDigest(struct {
		Version  int                   `json:"version"`
		Host     ProcessHostIdentity   `json:"host"`
		Launches []ProcessLaunchRecord `json:"launches"`
	}{p.Version, p.Host, launches})
}

func DecodeProcessRecoveryRecord(raw json.RawMessage) (ProcessRecoveryRecord, error) {
	var p ProcessRecoveryRecord
	fields, err := recoveryObject(raw, &p, "version", "host", "launches", "digest")
	if err != nil {
		return p, err
	}
	if p.Version != ProcessDrainRecoveryVersion || len(p.Launches) == 0 {
		return p, recoveryInvalid("recovery inventory")
	}
	if p.Host, err = DecodeProcessHostIdentity(fields["host"]); err != nil {
		return p, err
	}
	var entries []json.RawMessage
	if json.Unmarshal(fields["launches"], &entries) != nil {
		return p, recoveryInvalid("recovery inventory")
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		launch, err := DecodeProcessLaunchRecord(entry)
		if err != nil {
			return p, err
		}
		if seen[launch.Nonce] {
			return p, recoveryInvalid("duplicate launch")
		}
		seen[launch.Nonce] = true
	}
	digest, err := recoveryRecordDigest(p)
	if err != nil || !processHoldDigest(p.Digest) || digest != p.Digest {
		return p, recoveryInvalid("recovery digest")
	}
	return p, nil
}

func recoveryProof(fields map[string]json.RawMessage) (ProcessRecoveryRecord, ProcessDrain, error) {
	o, err := DecodeProcessRecoveryRecord(fields["observation"])
	if err != nil {
		return o, ProcessDrain{}, err
	}
	d, err := DecodeProcessDrain(fields["drain"])
	if err != nil {
		return o, d, recoveryInvalid("census drain")
	}
	if len(o.Launches) != len(d.Evidence) {
		return o, d, recoveryInvalid("census coverage")
	}
	seen := map[string]bool{}
	for _, e := range d.Evidence {
		if seen[e.Nonce] {
			return o, d, recoveryInvalid("census coverage")
		}
		seen[e.Nonce] = true
		found := false
		for _, l := range o.Launches {
			if l.Nonce != e.Nonce || l.Evidence == nil || l.Phase != "finished" {
				continue
			}
			a, _ := recoveryDigest(recoveryEvidence(e))
			b, _ := recoveryDigest(recoveryEvidence(*l.Evidence))
			if a != b || d.State == "proven_drained" && l.Uncertainty == "sticky" {
				return o, d, recoveryInvalid("census evidence")
			}
			found = true
		}
		if !found {
			return o, d, recoveryInvalid("census coverage")
		}
	}
	return o, d, nil
}

func DecodeWorkerProcessRecoveryApplyParams(raw json.RawMessage) (WorkerProcessRecoveryApplyParams, error) {
	var p WorkerProcessRecoveryApplyParams
	fields, err := recoveryObject(raw, &p, "version", "action", "hold_id", "expected_hold_revision", "operation_id", "host")
	if err != nil {
		return p, err
	}
	if p.Version != ProcessDrainRecoveryVersion || !processHoldLabel(p.HoldID) || !processHoldOperationID(p.OperationID) || !processHoldReleasableRevision(p.ExpectedHoldRevision) {
		return p, recoveryInvalid("apply identity")
	}
	if p.Host, err = DecodeProcessHostIdentity(fields["host"]); err != nil {
		return p, err
	}
	has := func(key string) bool { _, ok := fields[key]; return ok }
	switch p.Action {
	case "begin_census":
		if !processHoldDigest(p.RecoveryDigest) || has("census_id") || has("observation") || has("drain") {
			return p, recoveryInvalid("begin members")
		}
		if p.ExpectedHoldRevision >= math.MaxInt64-2 {
			return p, recoveryInvalid("begin revision headroom")
		}
	case "finish_census":
		if !processHoldDigest(p.RecoveryDigest) || !processHoldOperationID(p.CensusID) || p.CensusID == p.OperationID {
			return p, recoveryInvalid("finish members")
		}
		o, d, err := recoveryProof(fields)
		if err != nil {
			return p, err
		}
		if o.Host != p.Host {
			return p, recoveryInvalid("census host")
		}
		p.Observation, p.Drain = &o, &d
	case "read_receipt":
		if has("recovery_digest") || has("census_id") || has("observation") || has("drain") {
			return p, recoveryInvalid("read members")
		}
	default:
		return p, recoveryInvalid("apply action")
	}
	return p, nil
}

func recoveryDrainDigest(d ProcessDrain) (string, error) {
	d.Evidence = append([]execproc.ProcessEvidence{}, d.Evidence...)
	for i := range d.Evidence {
		d.Evidence[i] = recoveryEvidence(d.Evidence[i])
	}
	sort.Slice(d.Evidence, func(i, j int) bool { return d.Evidence[i].Nonce < d.Evidence[j].Nonce })
	return recoveryDigest(d)
}

func DecodeWorkerProcessRecoveryApplyResult(raw json.RawMessage) (WorkerProcessRecoveryApplyResult, error) {
	var p WorkerProcessRecoveryApplyResult
	fields, err := recoveryObject(raw, &p, "action", "operation_id", "census_id", "hold_id", "expected_hold_revision", "resulting_hold_revision", "recovery_digest", "state", "recorded_at", "queue_effect", "replayed")
	if err != nil {
		return p, err
	}
	if !processHoldOperationID(p.OperationID) || !processHoldOperationID(p.CensusID) || !processHoldLabel(p.HoldID) || !processHoldDigest(p.RecoveryDigest) || !processHoldReleasableRevision(p.ExpectedHoldRevision) || !processHoldReleasableRevision(p.ResultingHoldRevision) || p.ResultingHoldRevision != p.ExpectedHoldRevision+1 {
		return p, recoveryInvalid("receipt identity or revision")
	}
	if p.RecordedAt.IsZero() {
		return p, recoveryInvalid("receipt time")
	}
	switch p.Action {
	case "begin_census":
		if p.OperationID != p.CensusID || p.State != "held_unknown" || p.QueueEffect != "still_held" || p.ExpectedHoldRevision >= math.MaxInt64-2 {
			return p, recoveryInvalid("begin receipt")
		}
		for _, key := range []string{"proof_digest", "observation", "drain"} {
			if _, ok := fields[key]; ok {
				return p, recoveryInvalid("begin receipt members")
			}
		}
	case "finish_census":
		if p.CensusID == p.OperationID {
			return p, recoveryInvalid("finish receipt census")
		}
		o, d, err := recoveryProof(fields)
		if err != nil {
			return p, err
		}
		digest, err := recoveryDrainDigest(d)
		if err != nil || !processHoldDigest(p.ProofDigest) || p.ProofDigest != digest {
			return p, recoveryInvalid("proof digest")
		}
		if d.State == "unknown" {
			if p.State != "held_unknown" || p.QueueEffect != "still_held" {
				return p, recoveryInvalid("unknown receipt outcome")
			}
		} else if p.State != "proven_drained" || (p.QueueEffect != "requeued" && p.QueueEffect != "not_runnable" && p.QueueEffect != "still_held") {
			return p, recoveryInvalid("positive receipt outcome")
		}
		p.Observation, p.Drain = &o, &d
	default:
		return p, recoveryInvalid("receipt action")
	}
	return p, nil
}

func ProcessRecoveryBeginOperationID(finish string) (string, error) {
	if !processHoldOperationID(finish) {
		return "", recoveryInvalid("finish operation ID")
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("weft:process-recovery:begin:"+finish)).String(), nil
}
