// Package taskupdate provides a model-neutral resolver for the
// tasks-update field parsing logic used by the live plugin handler at
// plugins/weft-local/handlers_core.go.
//
// # Why model-neutral
//
// The resolver stays model-neutral so handler code can adapt in/out without
// coupling field resolution to persistence types.
//
// # Semantics
//
// Resolve takes two field collections — top-level params and
// (optional) nested update_fields — plus an optional sanitizer for
// free-form strings (title, description, acceptance_criteria). It
// applies these rules in order:
//
//  1. Top-level wins: if a top-level field is non-nil, it is used.
//  2. Nested fills gaps: otherwise, the nested update_fields value (if
//     non-nil) is used.
//  3. needs_design normalization: if needs_design is set (in either
//     source), it is translated to a target status (true →
//     needs_design, false → todo). If status is also explicitly set
//     to a different value, the resolver returns an error so callers
//     get a loud rejection instead of a silent precedence surprise.
//
// # Clear semantics
//
// The convention enforced uniformly across all clearable fields:
//
//   - missing key (nil pointer)  → no change
//   - empty string in update_fields → CLEAR the field (write empty/NULL)
//   - non-empty value             → SET the field
//
// Two exceptions are intentional:
//
//   - priority is a NOT-NULL CHECK-constrained enum (critical, high,
//     medium, low). Empty string is invalid — callers must send one
//     of the four values to change it. The resolver returns an error
//     if priority is an empty string.
//   - estimated_hours uses zero (not nil) as the "unset" value. The
//     resolver passes through zero verbatim; storage treats zero as
//     unset.
package taskupdate

import (
	"encoding/json"
	"errors"
	"fmt"
)

// SanitizeFn is a callback that strips embedded MCP tool-call framing
// from free-form string inputs. The resolver invokes it once per
// free-form field with the field name and the raw value, and uses the
// returned cleaned string.
//
// Callers that do not need sanitization may pass nil; the resolver
// will pass strings through verbatim.
type SanitizeFn func(field, raw string) string

// Fields is a neutral collection of task-update field values. All
// fields are pointers so that "missing" (nil) and "empty/zero" (set
// to "" or 0.0) can be distinguished — the same distinction both
// call-site shapes (struct unmarshal vs map[string]any) need to
// represent.
type Fields struct {
	Title               *string
	Description         *string
	AcceptanceCriteria  *string
	Status              *string
	Priority            *string
	AssignedTo          *string
	ReleaseID           *string
	NeedsDesign         *bool
	EstimatedHours      *float64
	WSJFUserValue       json.RawMessage
	WSJFTimeCriticality json.RawMessage
	WSJFRiskReduction   json.RawMessage
	WSJFJobSize         json.RawMessage
}

// Resolved is the output of Resolve. It contains the data-update
// fields ready to apply (no status — status changes flow through a
// separate lifecycle transition) plus an optional target Status to
// transition to and an opaque audit of which fields were sanitized.
//
// Callers convert the data-update fields back into their own model
// package's UpdateTask shape, and pass Status through to the
// lifecycle transition path.
type Resolved struct {
	Title               *string
	Description         *string
	AcceptanceCriteria  *string
	Priority            *string
	AssignedTo          *string
	ReleaseID           *string
	EstimatedHours      *float64
	WSJFUserValue       json.RawMessage
	WSJFTimeCriticality json.RawMessage
	WSJFRiskReduction   json.RawMessage
	WSJFJobSize         json.RawMessage
	// Status is the target status to transition to, or nil if no
	// status change was requested. The resolver normalizes
	// needs_design into Status before populating this field.
	Status *string
	// SanitizedFields lists field names whose string values were
	// passed through the sanitizer and modified. Callers may use this
	// to surface a guidance hint to the agent. The slice is nil if
	// no sanitization happened (or no sanitizer was provided).
	SanitizedFields []string
}

// ErrStatusNeedsDesignConflict is returned when both status and
// needs_design are set to incompatible values (e.g.
// status=in_progress + needs_design=true, where needs_design implies
// status=needs_design).
var ErrStatusNeedsDesignConflict = errors.New("status conflicts with needs_design")

// ErrInvalidPriority is returned when priority is set to an empty
// string (priority is NOT-NULL CHECK-constrained; clearing is not
// supported — callers must set one of critical/high/medium/low to
// change it).
var ErrInvalidPriority = errors.New("invalid priority")

// statusForNeedsDesign returns the target status that needs_design
// maps to. true → needs_design; false → todo.
func statusForNeedsDesign(nd bool) string {
	if nd {
		return "needs_design"
	}
	return "todo"
}

// Resolve combines top-level and nested update_fields into a single
// Resolved struct, applying precedence and normalization rules. See
// package documentation for the full rule set.
//
// Either top or nested may be a zero value (all-nil fields). If both
// are entirely nil, Resolved is also entirely nil (callers should
// then return their own "no fields supplied" error to the agent).
func Resolve(top, nested Fields, sanitize SanitizeFn) (Resolved, error) {
	merged := merge(top, nested)

	// Reject impossible combinations before sanitization so the
	// caller sees the same error regardless of whether sanitization
	// would have mutated the input.
	if merged.Priority != nil && *merged.Priority == "" {
		return Resolved{}, fmt.Errorf("%w: priority cannot be empty; send one of critical, high, medium, or low (or omit the field to leave it unchanged)", ErrInvalidPriority)
	}

	resolved := Resolved{
		WSJFUserValue:       merged.WSJFUserValue,
		WSJFTimeCriticality: merged.WSJFTimeCriticality,
		WSJFRiskReduction:   merged.WSJFRiskReduction,
		WSJFJobSize:         merged.WSJFJobSize,
	}
	if merged.Title != nil {
		resolved.Title = applySanitize(sanitize, "title", *merged.Title, &resolved.SanitizedFields)
	}
	if merged.Description != nil {
		resolved.Description = applySanitize(sanitize, "description", *merged.Description, &resolved.SanitizedFields)
	}
	if merged.AcceptanceCriteria != nil {
		resolved.AcceptanceCriteria = applySanitize(sanitize, "acceptance_criteria", *merged.AcceptanceCriteria, &resolved.SanitizedFields)
	}
	if merged.Priority != nil {
		v := *merged.Priority
		resolved.Priority = &v
	}
	if merged.AssignedTo != nil {
		v := *merged.AssignedTo
		resolved.AssignedTo = &v
	}
	if merged.ReleaseID != nil {
		v := *merged.ReleaseID
		resolved.ReleaseID = &v
	}
	if merged.EstimatedHours != nil {
		v := *merged.EstimatedHours
		resolved.EstimatedHours = &v
	}

	// Status normalization: needs_design overrides Status, but if
	// Status was also explicitly set to a different value, reject.
	var status *string
	if merged.Status != nil {
		v := *merged.Status
		status = &v
	}
	if merged.NeedsDesign != nil {
		target := statusForNeedsDesign(*merged.NeedsDesign)
		if status != nil && *status != target {
			return Resolved{}, fmt.Errorf("%w: status=%q, needs_design=%v (target status %q)", ErrStatusNeedsDesignConflict, *status, *merged.NeedsDesign, target)
		}
		status = &target
	}
	resolved.Status = status

	return resolved, nil
}

// merge combines top and nested per the "top wins, nested fills
// gaps" rule. It is a pure function over Fields and has no
// dependencies — easy to unit-test independently.
func merge(top, nested Fields) Fields {
	out := top
	if out.Title == nil {
		out.Title = nested.Title
	}
	if out.Description == nil {
		out.Description = nested.Description
	}
	if out.AcceptanceCriteria == nil {
		out.AcceptanceCriteria = nested.AcceptanceCriteria
	}
	if out.Status == nil {
		out.Status = nested.Status
	}
	if out.Priority == nil {
		out.Priority = nested.Priority
	}
	if out.AssignedTo == nil {
		out.AssignedTo = nested.AssignedTo
	}
	if out.ReleaseID == nil {
		out.ReleaseID = nested.ReleaseID
	}
	if out.NeedsDesign == nil {
		out.NeedsDesign = nested.NeedsDesign
	}
	if out.EstimatedHours == nil {
		out.EstimatedHours = nested.EstimatedHours
	}
	if out.WSJFUserValue == nil {
		out.WSJFUserValue = nested.WSJFUserValue
	}
	if out.WSJFTimeCriticality == nil {
		out.WSJFTimeCriticality = nested.WSJFTimeCriticality
	}
	if out.WSJFRiskReduction == nil {
		out.WSJFRiskReduction = nested.WSJFRiskReduction
	}
	if out.WSJFJobSize == nil {
		out.WSJFJobSize = nested.WSJFJobSize
	}
	return out
}

// applySanitize runs the sanitizer (if non-nil) on a value, records
// the field name in sanitized if the sanitizer changed the value,
// and returns a pointer to the (possibly modified) value.
func applySanitize(sanitize SanitizeFn, field, raw string, sanitized *[]string) *string {
	if sanitize == nil {
		v := raw
		return &v
	}
	cleaned := sanitize(field, raw)
	if cleaned != raw {
		*sanitized = append(*sanitized, field)
	}
	return &cleaned
}
