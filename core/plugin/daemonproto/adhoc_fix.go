package daemonproto

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

const CapabilityAdhocFix = "daemon:adhoc-fix-v1"
const MethodTaskAdhocFixPosition = "task_adhoc_fix_position"

var fixBranch = regexp.MustCompile("^refs/heads/weft/lease/[0-9a-f]{32}$")
var fixCommit = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")

func ValidFixBranch(s string) bool { return fixBranch.MatchString(s) }

// FixQuery selects one historical delivery within a pinned provider attachment.
type FixQuery struct {
	Version     int                  `json:"version"`
	Attachment  AdhocAttachmentScope `json:"attachment"`
	Task        string               `json:"task"`
	Branch      string               `json:"branch"`
	Process     string               `json:"process"`
	Fingerprint string               `json:"fingerprint"`
}

// FixPosition is an optimistic snapshot. The owner rechecks it under the reserve writer.
type FixPosition struct {
	Query      FixQuery         `json:"query"`
	Scope      AdhocEffectScope `json:"scope"`
	Updated    time.Time        `json:"updated"`
	Completion string           `json:"completion"`
	RunID      string           `json:"run_id"`
	Base       string           `json:"base"`
	Head       string           `json:"head"`
	Entry      string           `json:"entry"`
	Stage      string           `json:"stage"`
	Action     string           `json:"action"`
	StoredRef  string           `json:"stored_ref"`
	Revision   string           `json:"revision"`
}

// FixPrecondition binds the delivery and review digest to a signed reserve.
type FixPrecondition struct {
	Position  FixPosition `json:"position"`
	Operation string      `json:"operation"`
	Feedback  string      `json:"feedback_sha256"`
}

func (f FixPrecondition) Reason() string {
	p := f.Position
	return fmt.Sprintf("Ad hoc reviewer fix for %s at %s, source run %s, feedback SHA-256 %s", p.Query.Branch, p.Head, p.RunID, f.Feedback)
}

type FixAck struct {
	Version int    `json:"version"`
	History string `json:"history"`
}

func (q FixQuery) valid() bool {
	return q.Version == 1 && ValidFixBranch(q.Branch) && adhocID(q.Task) && q.Process != "" && ValidLifecycleDigest(q.Fingerprint) && validAdhocScope(q.Attachment.Task(q.Task, "scope", "1"))
}
func (p FixPosition) valid() bool {
	return p.Query.valid() && validAdhocScope(p.Scope) &&
		p.Scope.Attachment() == p.Query.Attachment && p.Scope.TaskRef == p.Query.Task && !p.Updated.IsZero() &&
		p.Completion != "" && adhocID(p.RunID) && fixCommit.MatchString(p.Base) && fixCommit.MatchString(p.Head) && len(p.Base) == len(p.Head) &&
		p.Entry != "" && p.Stage != "" && p.Action != "" && (p.StoredRef == "") == (p.Revision == "")
}
func DecodeFixQuery(raw json.RawMessage) (FixQuery, error) {
	return DecodeLifecycle[FixQuery](raw, func(v any) (bool, bool) { q, ok := v.(FixQuery); return ok && q.valid(), ok })
}
func DecodeFixPosition(raw json.RawMessage, q FixQuery) (FixPosition, error) {
	return DecodeLifecycle[FixPosition](raw, func(v any) (bool, bool) { p, ok := v.(FixPosition); return ok && p.Query == q && p.valid(), ok })
}
