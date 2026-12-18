package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/plugin"
)

// cliAppStartupError marks App boot through Cobra's pre-run hook, where the
// earlier startup boundary was skipped. It preserves the original error chain.
type cliAppStartupError struct{ cause error }

func (e *cliAppStartupError) Error() string { return e.cause.Error() }
func (e *cliAppStartupError) Unwrap() error { return e.cause }

func emitPluginFailureDiagnostics(w io.Writer, err error, startup bool) {
	emitPluginFailureDiagnosticsWith(w, err, startup, func(name string) pluginCheckReport { return inspectPluginBuilds(projectRoot(), name) })
}

func emitPluginFailureDiagnosticsWith(w io.Writer, err error, startup bool, inspect func(string) pluginCheckReport) {
	if err == nil {
		return
	}
	var expected *app.ExpectedStoreRefusal
	if errors.As(err, &expected) {
		return
	}
	var appBoot *cliAppStartupError
	startup = startup || errors.As(err, &appBoot)
	names := map[string]bool{}
	var ownerName string
	var owner interface{ PluginOwner() string }
	if errors.As(err, &owner) {
		ownerName = owner.PluginOwner()
		if ownerName != "" {
			names[ownerName] = true
		}
	}
	var boot *app.PluginStartupError
	if errors.As(err, &boot) {
		startup = true
		for _, f := range boot.Failures {
			if f.Plugin != "" {
				names[f.Plugin] = true
			}
		}
	}
	if len(names) == 0 && !startup {
		return
	}
	// Default logging suppresses slog.Warn. Write directly to stderr or this
	// diagnostic recreates the invisible-warning failure it is intended to fix.
	// The caller retains the original error, stdout and exit status.
	if os.Getenv(plugincheck.DisableDiagnostics) == "1" {
		_, _ = fmt.Fprintf(w, "plugin build-version check: outcome=DISABLED reason=explicit_override (%s=1); original failure retained\n", plugincheck.DisableDiagnostics)
		return
	}
	if !pluginSkewPlausible(err, startup) {
		_, _ = fmt.Fprintf(w, "plugin build-version check: skipped (failure is not a plugin protocol or startup error); run weft plugin check %s to verify builds\n", ownerName)
		return
	}
	if len(names) == 0 {
		_, _ = fmt.Fprintln(w, "Plugin startup candidate inventory: failing owner unknown; no causal attribution.")
		names[""] = true
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		r := inspect(name)
		if name != "" && r.Outcome == PluginOutcomeAbsent {
			r.Outcome = plugincheck.OutcomeUnverifiable
			r.ExitCode = 2
			r.Reason = "unknown_install_path"
		}
		_ = printPluginCheck(w, r, "text")
	}
	_, _ = fmt.Fprintf(w, "To disable automatic failure diagnostics explicitly, set %s=1; this does not establish alignment or suppress the original command failure.\n", plugincheck.DisableDiagnostics)
}

// errorKindAdhocReferenceInvalid and errorKindStrictJSONUpgradeRequired name a
// decoder that rejected a field it did not recognize. That is the signature of
// a plugin built against an older core contract: the host's newer wire shape
// reaches an older strict JSON decoder.
const (
	errorKindAdhocReferenceInvalid     = "adhoc_reference_invalid"
	errorKindStrictJSONUpgradeRequired = "strict_json_upgrade_required"
)

// Build skew is plausible at startup (including typed startup failures) or with
// typed evidence of incompatible versions, framing, a missing method/action, or
// a strict-decoder refusal of a newer wire field. ProtocolError also carries
// domain refusals, so only specific codes and kinds qualify. Error text and
// plugin ownership alone are insufficient.
func pluginSkewPlausible(err error, startup bool) bool {
	var frame *transport.FrameSizeError
	if startup || errors.Is(err, plugin.ErrVersionMismatch) || errors.As(err, &frame) {
		return true
	}
	protocol := publishedProtocolError(err)
	if protocol == nil {
		return false
	}
	switch protocol.ErrorKind() {
	case errorKindAdhocReferenceInvalid, errorKindStrictJSONUpgradeRequired:
		return true
	}
	switch protocol.Code {
	case transport.ProtocolCodeFrameTooLarge, transport.ProtocolCodeInvalidMessage, transport.ProtocolCodeInvalidRequest,
		"METHOD_NOT_FOUND", "UNKNOWN_METHOD", "UNKNOWN_ACTION":
		return true
	case transport.ProtocolCodeNotFound:
		return protocol.ErrorKind() == daemonproto.ErrorKindMethodNotFound
	default:
		return false
	}
}

// publishedProtocolError returns the sanitized provider envelope a typed failure
// publishes behind PublicAdhocError, falling back to the error chain. Ad hoc
// recovery errors keep the provider envelope out of Unwrap, so errors.As on
// *transport.ProtocolError alone would miss the refusal kind.
func publishedProtocolError(err error) *transport.ProtocolError {
	var published interface {
		PublicAdhocError() *transport.ProtocolError
	}
	if errors.As(err, &published) {
		if protocol := published.PublicAdhocError(); protocol != nil {
			return protocol
		}
	}
	var protocol *transport.ProtocolError
	errors.As(err, &protocol)
	return protocol
}
