package daemonproto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
)

const (
	MethodEnvironmentProblems     = "environment_problems"
	CapabilityEnvironmentProblems = "execution:environment-problems-v1"
)

type EnvironmentProblemsParams struct {
	Version           int    `json:"version"`
	Mode              string `json:"mode"`
	Root              string `json:"root"`
	ProviderNamespace string `json:"provider_namespace"`
	ProjectID         string `json:"project_id,omitempty"`
	RunID             string `json:"run_id,omitempty"`
	Limit             int    `json:"limit,omitempty"`
	After             string `json:"after,omitempty"`
}

type EnvironmentProblemsResult struct {
	EnvironmentProblemsParams
	Items []EnvironmentProblemRow `json:"items"`
	Next  string                  `json:"next,omitempty"`
}

type EnvironmentProblemRow struct {
	Source      string `json:"source"`
	RunID       string `json:"run_id"`
	Attempt     uint64 `json:"attempt"`
	ExecutionID string `json:"execution_id"`
	Generation  string `json:"generation"`
	ProjectID   string `json:"project_id"`
	TaskID      string `json:"task_id"`
	OccurredAt  string `json:"occurred_at"`
	Kind        string `json:"kind"`
	Detail      string `json:"detail"`
	Pending     bool   `json:"pending"`
}

// A cursor is a scoped position, never proof of read authority.
type environmentPosition struct {
	Scope      string `json:"scope"`
	OccurredAt string `json:"occurred_at"`
	RunID      string `json:"run_id"`
	Attempt    uint64 `json:"attempt"`
}

func (p EnvironmentProblemsParams) position(row EnvironmentProblemRow) environmentPosition {
	scope, _ := json.Marshal([]any{p.Version, p.Root, p.ProviderNamespace, p.ProjectID})
	sum := sha256.Sum256(scope)
	return environmentPosition{base64.RawURLEncoding.EncodeToString(sum[:]), row.OccurredAt, row.RunID, row.Attempt}
}

// Cursor encodes the last consumed row for the next pending read.
func (p EnvironmentProblemsParams) Cursor(row EnvironmentProblemRow) string {
	raw, _ := json.Marshal(p.position(row))
	return base64.RawURLEncoding.EncodeToString(raw)
}

func environmentID(s string) bool {
	return ValidLifecycleID(s) && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func (pos environmentPosition) valid() bool {
	at, err := timefmt.Parse(pos.OccurredAt)
	return err == nil && !at.IsZero() && timefmt.Format(at) == pos.OccurredAt && environmentID(pos.RunID) && pos.Attempt > 0
}

func (pos environmentPosition) before(next environmentPosition) bool {
	if pos.OccurredAt != next.OccurredAt {
		return pos.OccurredAt < next.OccurredAt
	}
	if pos.RunID != next.RunID {
		return pos.RunID < next.RunID
	}
	return pos.Attempt < next.Attempt
}

// AfterPosition validates the entire selector before returning a keyset
// boundary. A zero position denotes the beginning of the selected scope.
func (p EnvironmentProblemsParams) AfterPosition() (at, runID string, attempt uint64, err error) {
	pos, ok := p.boundary()
	if !ok {
		return "", "", 0, Error(CodeInvalidParams, "invalid environment report selector")
	}
	return pos.OccurredAt, pos.RunID, pos.Attempt, nil
}

func (p EnvironmentProblemsParams) boundary() (environmentPosition, bool) {
	var zero environmentPosition
	if p.Version != 1 || !filepath.IsAbs(p.Root) || filepath.Clean(p.Root) != p.Root ||
		strings.ContainsFunc(p.Root, unicode.IsControl) || !environmentID(p.ProviderNamespace) ||
		(p.ProjectID != "" && !environmentID(p.ProjectID)) {
		return zero, false
	}
	if p.Mode == "inspect" {
		return zero, environmentID(p.RunID) && p.Limit == 0 && p.After == ""
	}
	if p.Mode != "pending" || p.RunID != "" || p.Limit < 1 || p.Limit > 100 || len(p.After) > 8192 {
		return zero, false
	}
	if p.After == "" {
		return zero, true
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(p.After)
	var pos environmentPosition
	if err != nil || DecodeClosed(raw, &pos) != nil || !pos.valid() {
		return zero, false
	}
	row := EnvironmentProblemRow{OccurredAt: pos.OccurredAt, RunID: pos.RunID, Attempt: pos.Attempt}
	return pos, p.Cursor(row) == p.After
}

// Check presence on the original object after strict decoding. Explicit
// zero-valued optional selectors would otherwise disappear on round trip.
func decodeEnvironmentObject(raw json.RawMessage, dst any) error {
	if len(raw) > transport.DefaultMaxFrameBytes {
		return Error(CodeInvalidParams, "environment report frame too large")
	}
	if err := DecodeClosed(raw, dst); err != nil {
		return err
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || !completeLifecycleFields(obj, reflect.TypeOf(dst)) {
		return Error(CodeInvalidParams, "missing environment report field")
	}
	if obj["project_id"] == "" || obj["run_id"] == "" || obj["after"] == "" || obj["next"] == "" || obj["limit"] == float64(0) {
		return Error(CodeInvalidParams, "empty environment report selector")
	}
	return nil
}

func DecodeEnvironmentProblemsParams(raw json.RawMessage) (EnvironmentProblemsParams, error) {
	var p EnvironmentProblemsParams
	if err := decodeEnvironmentObject(raw, &p); err != nil {
		return EnvironmentProblemsParams{}, err
	}
	if _, ok := p.boundary(); !ok {
		return EnvironmentProblemsParams{}, Error(CodeInvalidParams, "invalid environment report selector")
	}
	return p, nil
}

func (row EnvironmentProblemRow) validFor(p EnvironmentProblemsParams) bool {
	switch row.Source {
	case "adhoc", "worker", "coordinated":
	default:
		return false
	}
	problem := executor.EnvironmentProblem{Kind: row.Kind, Detail: row.Detail}
	return problem.Valid() && environmentID(row.ExecutionID) && ValidLifecycleGeneration(row.Generation) && environmentID(row.ProjectID) && environmentID(row.TaskID) &&
		(p.ProjectID == "" || row.ProjectID == p.ProjectID) &&
		(p.Mode == "pending" && row.Pending || p.Mode == "inspect" && row.RunID == p.RunID)
}

// DecodeEnvironmentProblemsResult checks the echoed request, including its
// original cursor, before accepting any row. Never return partial results.
func DecodeEnvironmentProblemsResult(raw json.RawMessage, want EnvironmentProblemsParams) (EnvironmentProblemsResult, error) {
	var none, r EnvironmentProblemsResult
	if err := decodeEnvironmentObject(raw, &r); err != nil {
		return none, err
	}
	prev, ok := want.boundary()
	if !ok || want != r.EnvironmentProblemsParams || len(r.Items) > max(1, want.Limit) {
		return none, Error(CodeInternal, "environment report response scope or size mismatch")
	}
	type key struct {
		run     string
		attempt uint64
	}
	seen := make(map[key]bool, len(r.Items))
	for _, row := range r.Items {
		k := key{row.RunID, row.Attempt}
		pos := want.position(row)
		if !row.validFor(want) || !pos.valid() || !prev.before(pos) || seen[k] {
			return none, Error(CodeInternal, "invalid environment report row")
		}
		seen[k] = true
		prev = pos
	}
	if r.Next != "" && (want.Mode != "pending" || len(r.Items) == 0 || r.Next != want.Cursor(r.Items[len(r.Items)-1])) {
		return none, Error(CodeInternal, "invalid environment report continuation")
	}
	return r, nil
}
