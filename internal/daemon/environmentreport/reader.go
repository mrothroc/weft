// Package environmentreport reads committed reports from the selected daemon.
package environmentreport

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
)

var ErrUnsupported = errors.New("daemon does not advertise environment report reads")

type Reader struct {
	scope     daemonproto.EnvironmentProblemsParams
	supported bool
	validate  func(string) error
	invoke    func(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

// NewReader takes the selected daemon binding and its pinned, response-decoding
// invoker. The composition root supplies the authorized root and namespace.
func NewReader(binding plugin.ComponentBinding, root, namespace string, validate func(string) error, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)) *Reader {
	r := &Reader{scope: daemonproto.EnvironmentProblemsParams{Version: 1, Root: root, ProviderNamespace: namespace}, validate: validate, invoke: invoke}
	for _, c := range binding.Capabilities {
		if binding.Component == "daemon" && binding.Owner != "" && c.Name == daemonproto.CapabilityEnvironmentProblems {
			r.supported = true
		}
	}
	return r
}

// Pending returns one provider page for the mixed inbox contributor.
func (r *Reader) Pending(ctx context.Context, project string, limit int, after string) (daemonproto.EnvironmentProblemsResult, error) {
	p := r.scope
	p.Mode, p.ProjectID, p.Limit, p.After = "pending", project, limit, after
	return r.read(ctx, p)
}

// Inspection identifies an existing run in the caller's authorized scope.
type Inspection struct {
	ProjectID string
	RunID     string
}

// Inspect returns nil for an absent report. A failed read is never absence.
func (r *Reader) Inspect(ctx context.Context, target Inspection) (*daemonproto.EnvironmentProblemRow, error) {
	p := r.scope
	p.Mode, p.ProjectID, p.RunID = "inspect", target.ProjectID, target.RunID
	result, err := r.read(ctx, p)
	if err != nil || len(result.Items) == 0 {
		return nil, err
	}
	return &result.Items[0], nil
}

func (r *Reader) read(ctx context.Context, p daemonproto.EnvironmentProblemsParams) (daemonproto.EnvironmentProblemsResult, error) {
	var none daemonproto.EnvironmentProblemsResult
	if r.validate == nil {
		return none, errors.New("environment report binding validation unavailable")
	}
	if err := r.validate(daemonproto.MethodEnvironmentProblems); err != nil {
		return none, err
	}
	if !r.supported {
		return none, ErrUnsupported
	}
	if r.invoke == nil {
		return none, errors.New("environment report transport unavailable")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return none, err
	}
	if _, err = daemonproto.DecodeEnvironmentProblemsParams(raw); err != nil {
		return none, err
	}
	reply, err := r.invoke(ctx, daemonproto.MethodEnvironmentProblems, raw)
	if changed := r.validate(daemonproto.MethodEnvironmentProblems); changed != nil {
		return none, changed
	}
	if err != nil {
		return none, err
	}
	result, err := daemonproto.DecodeEnvironmentProblemsResult(reply, p)
	if err != nil {
		return none, err
	}
	matcher, admissionErr := redaction.Environment(os.Environ())
	for i := range result.Items {
		row := &result.Items[i]
		row.Detail = safeDetail(row.Kind, row.Detail, matcher, admissionErr)
	}
	return result, nil
}

// A provider may not know secrets issued by this host. Redact again before
// exposing its result, and never echo the input or matcher error in the log.
func safeDetail(kind, detail string, matcher *redaction.Matcher, admissionErr error) string {
	// A successfully admitted empty inventory has a nil, policy-only matcher.
	if admissionErr == nil {
		clean := matcher.ReplaceWithPolicy(detail)
		if (executor.EnvironmentProblem{Kind: kind, Detail: clean}).Valid() {
			return clean
		}
	}
	slog.Debug("environment report detail replaced", "kind", kind, "limit_bytes", executor.EnvironmentProblemDetailLimit)
	return redaction.DiagnosticUnavailable
}
