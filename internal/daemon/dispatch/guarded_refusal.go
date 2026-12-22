package dispatch

import (
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// SubmissionNotSubmitted is the presentation disposition for a provider refusal
// that happened before anything was submitted. The durable journal still records
// the provider's rejected/unknown submission evidence.
const SubmissionNotSubmitted SubmissionDisposition = "not_submitted"

// guardedRefusalDiagnostic is the host's typed rendering of a provider's
// pre-admission guarded-dispatch refusal. It carries no provider message.
type guardedRefusalDiagnostic struct {
	reason         string
	kind           string
	engine         string
	mode           string
	supportedModes []string
	provider       string
	cause          error
}

func (e *guardedRefusalDiagnostic) Unwrap() error { return e.cause }

func unsupportedGuardedPush(q TaskEnqueuer, modes []string) error {
	pe, err := daemonproto.EncodeDispatchModeRefusal(daemonproto.DispatchModeRefusal{
		ErrorKind:      daemonproto.ErrorKindDispatchModeUnsupported,
		Rule:           daemonproto.DispatchModeRule,
		Mode:           daemonproto.DispatchModePush,
		SupportedModes: modes,
	})
	if err != nil {
		return err
	}
	diagnostic := guardedRefusalFromError(pe)
	if diagnostic == nil {
		return daemonproto.LifecycleInvalid("dispatch_mode_shape")
	}
	diagnostic.provider = lifecycleProviderName(q)
	diagnostic.cause = pe
	return diagnostic
}

func (e *guardedRefusalDiagnostic) Error() string {
	if e.reason != "" {
		return fmt.Sprintf("pool options refused (code=%q reason_code=%q)", daemonproto.CodeInvalidParams, e.reason)
	}
	if e.kind == daemonproto.ErrorKindCompletionEvidenceUnsupported {
		return fmt.Sprintf("the selected engine %s lacks completion-evidence support", e.engine)
	}
	return e.modeCause()
}

func (e *guardedRefusalDiagnostic) modeCause() string {
	if e.provider != "" {
		// Drop the unadvertised wording with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
		if len(e.supportedModes) == 0 {
			return fmt.Sprintf("guarded %s dispatch is unsupported because provider %s has not advertised guarded dispatch modes", e.mode, e.provider)
		}
		return fmt.Sprintf("guarded %s dispatch is unsupported by provider %s. Supported modes are [%s]", e.mode, e.provider, strings.Join(e.supportedModes, ", "))
	}
	if e.mode == "" {
		return "guarded dispatch is unsupported by this provider"
	}
	return "guarded " + e.mode + " dispatch is unsupported by this provider"
}

func (e *guardedRefusalDiagnostic) modeNextStep() string {
	if len(e.supportedModes) == 0 {
		return "Use a dispatch mode the provider supports, or select a provider that supports guarded dispatch."
	}
	return "Use one of the provider's supported dispatch modes: " + strings.Join(e.supportedModes, ", ") + "."
}

// guardedRefusalFromError decodes a typed guarded-dispatch refusal from any
// protocol error in the cause chain.
func guardedRefusalFromError(err error) *guardedRefusalDiagnostic {
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		return decodeGuardedRefusal(pe, lifecycleRefusal)
	}
	return nil
}

type refusalSource int

const (
	lifecycleRefusal refusalSource = iota
	enqueueRefusal
)
const dispatchOptionsInvalid = "dispatch_options_invalid"

// decodeGuardedRefusal recognizes one of the provider's closed typed refusals,
// returning nil for any other protocol error.
func decodeGuardedRefusal(pe *transport.ProtocolError, source refusalSource) *guardedRefusalDiagnostic {
	if pe == nil {
		return nil
	}
	// The legacy enqueue reason is a bounded display token, never policy.
	if source == enqueueRefusal && pe.Code == daemonproto.CodeInvalidParams && len(pe.Details) == 2 && pe.HasValidatedErrorEvidence() {
		kind, _ := pe.Details[daemonproto.ErrorKindDetailKey].(string)
		reason, _ := pe.Details[daemonproto.DeclineReasonDetailKey].(string)
		if kind == dispatchOptionsInvalid && uploadReasonPattern.MatchString(reason) {
			return &guardedRefusalDiagnostic{kind: kind, reason: reason}
		}
	}
	if p, err := daemonproto.DecodeDispatchCompletionEvidenceRefusal(pe); err == nil {
		return &guardedRefusalDiagnostic{kind: daemonproto.ErrorKindCompletionEvidenceUnsupported, engine: p.Engine}
	}
	if p, err := daemonproto.DecodeDispatchModeRefusal(pe); err == nil {
		return &guardedRefusalDiagnostic{kind: daemonproto.ErrorKindDispatchModeUnsupported, mode: p.Mode, supportedModes: append([]string(nil), p.SupportedModes...)}
	}
	return nil
}

// DiagnoseGuardedRefusal turns a typed guarded-dispatch refusal into a host
// presentation. It deliberately uses the provider's own vocabulary instead of
// the generic lifecycle-capability lead.
func DiagnoseGuardedRefusal(err error) *AdhocDiagnostic {
	var g *guardedRefusalDiagnostic
	if !errors.As(err, &g) || g == nil {
		return nil
	}
	d := &AdhocDiagnostic{ErrorKind: g.kind, Details: map[string]any{"error_kind": g.kind, "submission_outcome": string(SubmissionNotSubmitted)}}
	switch g.kind {
	case daemonproto.ErrorKindProviderOptionsInvalid, dispatchOptionsInvalid:
		d.Code = daemonproto.CodeInvalidParams
		d.ReasonCode = g.reason
		d.Cause = "Provider refused pool options."
		if g.kind == dispatchOptionsInvalid {
			delete(d.Details, "submission_outcome")
		}
	case daemonproto.ErrorKindCompletionEvidenceUnsupported:
		d.Code = daemonproto.CodeCompletionEvidenceUnsupported
		d.Cause = fmt.Sprintf("the selected engine %s lacks completion-evidence support", g.engine)
		d.NextStep = "Choose an engine that supports completion evidence, or run without guarded dispatch."
		d.Details["engine"] = g.engine
	case daemonproto.ErrorKindDispatchModeUnsupported:
		d.Code = transport.ProtocolCodeInvalid
		d.Cause = g.modeCause()
		d.NextStep = g.modeNextStep()
		d.Details["rule"] = daemonproto.DispatchModeRule
		if g.provider != "" {
			d.Details["provider"] = g.provider
		}
		if g.mode != "" {
			d.Details["mode"] = g.mode
		}
		if len(g.supportedModes) > 0 {
			d.Details["supported_modes"] = append([]string(nil), g.supportedModes...)
		}
	default:
		return nil
	}
	d.Message = d.Cause
	return d
}
