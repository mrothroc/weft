package pluginproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

func dispatch(ctx context.Context, bt app.ActiveBundleTool, arguments map[string]any, stdout, stderr io.Writer) error {
	return dispatchRendered(ctx, bt, arguments, stdout, stderr, outputPassthrough)
}

func dispatchRendered(ctx context.Context, bt app.ActiveBundleTool, arguments map[string]any, stdout, stderr io.Writer, view pluginOutputView) (resultErr error) {
	defer func() {
		var failure commandError
		if errors.As(resultErr, &failure) {
			failure.owner = bt.OwnerPlugin
			resultErr = failure
		}
	}()
	if bt.Transport == nil {
		return refuseNoTransport(bt, arguments, stderr)
	}

	if err := plugin.RefuseUnknownToolArguments(bt.Schema, arguments); err != nil {
		renderOODAError(stderr, "INVALID_PARAMS", err.Error(), nil, bt.ServingIdentity)
		return commandFailed("INVALID_PARAMS", err.Error())
	}

	timeout := bt.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	component := bt.Component
	if component == "" {
		component = "tools"
	}
	method := "handle"
	params := map[string]any{
		"tool":      bt.Name,
		"arguments": arguments,
	}
	if component != "tools" {
		if action, ok := arguments["action"].(string); ok && action != "" {
			method = action
			params = arguments
		}
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		message := fmt.Sprintf("failed to marshal command arguments: %v", err)
		renderOODAError(stderr, "INVALID_PARAMS", message, map[string]any{
			"next_action": "check command flags and retry",
		}, bt.ServingIdentity)
		return commandFailed("INVALID_PARAMS", message)
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req := &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: component,
		Method:    method,
		Params:    paramsJSON,
		RequestID: uuid.NewString(),
	}

	resp, err := bt.Transport.Send(ctx, req)
	if err != nil {
		var protocolErr *plugin.ProtocolError
		if errors.As(err, &protocolErr) && protocolErr != nil {
			renderOODAError(stderr, protocolErr.Code, protocolErr.Message, protocolErr.Details, bt.ServingIdentity)
			return commandFailedWithCause(protocolErr.Code, protocolErr.Message, err)
		}
		if ctx.Err() == context.DeadlineExceeded {
			message := fmt.Sprintf("plugin command %q timed out after %s", bt.Name, timeout)
			renderOODAError(stderr, "TIMEOUT", message, map[string]any{
				"next_action": "retry when the owning plugin is responsive",
			}, bt.ServingIdentity)
			return commandFailedWithCause("TIMEOUT", message, err)
		}
		message := fmt.Sprintf("plugin command %q unavailable: %v", bt.Name, err)
		renderOODAError(stderr, "PROVIDER_UNAVAILABLE", message, map[string]any{
			"next_action": "check that the owning plugin is active and retry",
		}, bt.ServingIdentity)
		return commandFailedWithCause("PROVIDER_UNAVAILABLE", message, err)
	}
	if resp == nil {
		message := fmt.Sprintf("plugin command %q unavailable: empty response", bt.Name)
		renderOODAError(stderr, "PROVIDER_UNAVAILABLE", message, map[string]any{
			"next_action": "check that the owning plugin is active and retry",
		}, bt.ServingIdentity)
		return commandFailed("PROVIDER_UNAVAILABLE", message)
	}
	if resp.Error != nil {
		renderOODAError(stderr, resp.Error.Code, resp.Error.Message, resp.Error.Details, bt.ServingIdentity)
		return commandFailedWithCause(resp.Error.Code, resp.Error.Message, resp.Error)
	}

	result := resp.Result
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	if handled, err := dispatchCLIControl(result, bt, view, stdout, stderr); handled {
		return err
	}
	framed := append(append([]byte(nil), result...), '\n')
	actions, _ := bt.Schema["x-weft-deprecated-actions"].(map[string]any)
	action, _ := arguments["action"].(string)
	replacement, _ := actions[action].(string)
	if replacement == "" || strings.IndexFunc(replacement, unicode.IsControl) >= 0 {
		return emitPluginStreams(framed, nil, bt, view, stdout, stderr)
	}
	// Empty writes can fail on a closed descriptor. Keep real renderer
	// errors authoritative, and make the advisory line best effort.
	if err := emitPluginStreams(framed, nil, bt, view, stdout, nonemptyStream{stderr}); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stderr, "Deprecated. Use", replacement)
	return nil
}

// refuseNoTransport classifies a dispatch whose route carries no transport.
//
// A stale bootstrap action route and an absent plugin look identical at the
// dispatch seam, but they have different remedies. Register only plans routes
// for the actions present in the live owner's schema, so an action the
// embedded manifest advertised but the live owner dropped keeps its bootstrap
// registration and its nil transport. When a live owner is registered for the
// tool and does not serve the requested action, name that provider and the
// actions it does serve instead of telling the operator to look for a broken
// plugin. Otherwise the route is genuinely unbacked; when nothing live is
// registered for any tool, say so and point at project initialization.
func refuseNoTransport(bt app.ActiveBundleTool, arguments map[string]any, stderr io.Writer) error {
	if live, ok := liveOwner(bt.Name); ok {
		if action, _ := arguments["action"].(string); action != "" && !servesAction(live, action) {
			message := fmt.Sprintf("%s action %q is not served by the active provider %s",
				bt.Name, action, providerLabel(live.ServingIdentity))
			served := actionEnum(live.Schema)
			listing := strings.Join(served, ", ")
			if listing == "" {
				listing = "(none)"
			}
			nextAction := fmt.Sprintf("run %q to list the actions %s serves: %s",
				"weft "+bt.Name+" --help", live.ServingIdentity.ID, listing)
			renderOODAError(stderr, "ACTION_NOT_SERVED", message, map[string]any{
				"next_action": nextAction,
			}, live.ServingIdentity)
			return commandFailed("ACTION_NOT_SERVED", message)
		}
	}

	message := fmt.Sprintf("plugin command %q unavailable: no transport", bt.Name)
	nextAction := "check that the owning plugin is active and retry"
	if !hasLiveRoute() {
		message = fmt.Sprintf("plugin command %q unavailable: no plugin is running here", bt.Name)
		nextAction = `run "weft init" to initialize a project; in an initialized project, check the plugin startup errors above`
	}
	renderOODAError(stderr, "PROVIDER_UNAVAILABLE", message, map[string]any{
		"next_action": nextAction,
	}, bt.ServingIdentity)
	return commandFailed("PROVIDER_UNAVAILABLE", message)
}

// servesAction reports whether the tool's manifest schema advertises action.
func servesAction(bt app.ActiveBundleTool, action string) bool {
	for _, served := range actionEnum(bt.Schema) {
		if served == action {
			return true
		}
	}
	return false
}

// providerLabel renders a manifest-derived serving identity as a quoted id
// with an origin/version suffix when either is declared. The label is the only
// provider name the refusal uses, so it stays free of hard-coded product names.
func providerLabel(identity plugin.ServingPluginIdentity) string {
	label := fmt.Sprintf("%q", identity.ID)
	if suffix := strings.TrimSpace(identity.Origin + " " + identity.Version); suffix != "" {
		label += " (" + suffix + ")"
	}
	return label
}

type commandError struct {
	owner    string
	code     string
	message  string
	exitCode int
	cause    error
}

func commandFailed(code, message string) error {
	return commandFailedWithCause(code, message, nil)
}

func commandFailedWithCause(code, message string, cause error) error {
	return commandError{code: code, message: message, exitCode: 1, cause: cause}
}

func commandFailedWithExit(code, message string, exitCode int) error {
	if exitCode < 1 || exitCode > 125 {
		exitCode = 1
	}
	return commandError{code: code, message: message, exitCode: exitCode}
}

// PluginOwner optionally identifies the provider without changing error text or exit policy.
func (e commandError) PluginOwner() string { return e.owner }

func (e commandError) Unwrap() error { return e.cause }

func (e commandError) Error() string {
	if e.message == "" {
		return e.code
	}
	return e.code + ": " + e.message
}

// ExitCode lets the top-level CLI preserve a plugin command's documented
// policy-vs-operational status while ordinary plugin errors remain exit 1.
func (e commandError) ExitCode() int {
	if e.exitCode == 0 {
		return 1
	}
	return e.exitCode
}

type nonemptyStream struct{ io.Writer }

func (w nonemptyStream) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	return w.Writer.Write(data)
}
