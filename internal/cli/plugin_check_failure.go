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

// Build skew is plausible at startup (including typed startup failures) or with
// typed evidence of incompatible versions, framing, or a missing method/action.
// ProtocolError also carries domain refusals, so only specific codes and kinds
// qualify. Error text and plugin ownership alone are insufficient.
func pluginSkewPlausible(err error, startup bool) bool {
	var frame *transport.FrameSizeError
	if startup || errors.Is(err, plugin.ErrVersionMismatch) || errors.As(err, &frame) {
		return true
	}
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol == nil {
		return false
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
