package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
)

// RunEvent is the version-one open event envelope. Stage is always present;
// nil means a run-wide event. Extensions and opaque payload/artifact data survive
// round-trip. RunID/Attempt/LeaseGeneration must agree with private admission.
// Sequence orders the run, not timestamps. No bearer reference belongs here.
// Evidence strings cannot confer execution or terminal authority.
type RunEvent struct {
	SchemaVersion   int                        `json:"schema_version"`
	RunID           string                     `json:"run_id"`
	Attempt         uint64                     `json:"attempt"`
	EventID         string                     `json:"event_id"`
	Producer        string                     `json:"producer"`
	Sequence        uint64                     `json:"sequence"`
	LeaseGeneration string                     `json:"lease_generation"`
	Kind            string                     `json:"kind"`
	Stage           *string                    `json:"stage"`
	Timestamp       time.Time                  `json:"timestamp"`
	EvidenceLevel   string                     `json:"evidence_level"`
	Durability      string                     `json:"durability"`
	Payload         json.RawMessage            `json:"payload,omitempty"`
	ArtifactRef     json.RawMessage            `json:"artifact_ref,omitempty"`
	Extensions      map[string]json.RawMessage `json:"-"`
}
type runEventWire RunEvent

func (e RunEvent) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(runEventWire(e))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	reserved := map[string]bool{}
	for _, key := range jsonstrict.KeysOf(reflect.TypeFor[runEventWire]()) {
		reserved[key] = true
	}
	for k, v := range e.Extensions {
		for key := range reserved {
			if strings.EqualFold(k, key) {
				return nil, &jsonstrict.Error{Rule: "reserved_extension", Path: "$." + k}
			}
		}
		fields[k] = v
	}

	return json.Marshal(fields)
}
func (e *RunEvent) UnmarshalJSON(b []byte) error {
	keys := jsonstrict.KeysOf(reflect.TypeFor[runEventWire]())
	fields, err := jsonstrict.Object(b, keys, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return err
	}

	for _, k := range []string{"schema_version", "run_id", "attempt", "event_id", "producer", "sequence", "lease_generation", "kind", "stage", "timestamp", "evidence_level", "durability"} {
		if _, ok := fields[k]; !ok {
			return errors.New("missing event envelope field: " + k)
		}
	}
	var wire runEventWire
	if err := jsonstrict.Project(b, &wire, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return err
	}
	*e = RunEvent(wire)
	for _, k := range keys {
		delete(fields, k)
	}
	e.Extensions = fields
	return e.Validate()
}
func (e RunEvent) Validate() error {
	if e.SchemaVersion != 1 || e.RunID == "" || e.Attempt == 0 || e.EventID == "" || e.Producer == "" || e.Sequence == 0 || e.LeaseGeneration == "" || e.Kind == "" || e.Timestamp.IsZero() || e.EvidenceLevel == "" {
		return errors.New("incomplete or unsupported event envelope")
	}
	if _, offset := e.Timestamp.Zone(); offset != 0 {
		return errors.New("event timestamp must be UTC")
	}
	if e.Durability != "required" && e.Durability != "best-effort" {
		return errors.New("invalid event durability")
	}
	if RunEventDurability(e.Kind) == "required" && e.Durability != "required" {
		return errors.New("required event cannot be downgraded")
	}
	payload, artifact := bytes.TrimSpace(e.Payload), bytes.TrimSpace(e.ArtifactRef)
	if (len(payload) == 0 || string(payload) == "null") && (len(artifact) == 0 || string(artifact) == "null") {
		return errors.New("event needs payload or artifact reference")
	}
	return nil
}

// FreezeRunEvent copies every nested open value before delivery or retry.
func FreezeRunEvent(e RunEvent) (RunEvent, error) {
	b, err := canonicalRunEventJSON(e)
	if err != nil {
		return RunEvent{}, err
	}
	var copy RunEvent
	err = json.Unmarshal(b, &copy)
	return copy, err
}
func canonicalRunEventJSON(e RunEvent) ([]byte, error) {
	return canonicalRunJSON(e)
}

// canonicalRunJSON preserves JSON numbers while normalizing object key order.
func canonicalRunJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if err := jsonstrict.Validate(data, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}
	return json.Marshal(tree)
}
