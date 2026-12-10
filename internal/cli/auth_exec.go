package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/google/uuid"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func init() { authCmd.AddCommand(newAuthExecCommandMetadata()) }

type executionCredentialIssuer func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error)
type executionCredentialRouter interface {
	RouteComponent(context.Context, string, *plugin.Request) (*plugin.Response, error)
}

func newAuthExecCommandMetadata() *cobra.Command {
	command := &cobra.Command{Use: "exec --scope-id <reference> --subject-id <identity> [--ttl 1h] -- <program> [args...]", Short: "Run a program with a scoped execution credential", Long: "Run a program with a scoped execution credential. Terminal stdin is copied through a pipe: the child sees a pipe, not a TTY. Redirected stdin passes through unchanged.", SilenceUsage: true, SilenceErrors: true}
	command.Flags().String("scope-id", "", "Opaque execution scope reference")
	command.Flags().String("subject-id", "", "Executor identity")
	command.Flags().Duration("ttl", time.Hour, "Requested credential lifetime (whole seconds)")
	command.RunE = unboundInvocation
	return command
}

func newAuthExecCommand(issue executionCredentialIssuer, inputs runtimepath.ProcessInputs) *cobra.Command {
	command := newAuthExecCommandMetadata()
	command.RunE = func(cmd *cobra.Command, args []string) error {
		inputs := inputs.Clone()
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		fail := func(err error) error { return renderExecutionCredentialError(cmd, err) }
		if token, present := inputs.LookupEnv(coreplugin.TaskTokenEnvKey); present {
			if err := coreplugin.ValidateTaskToken(token, "environment"); err != nil {
				return fail(err)
			}
		}
		scope, _ := cmd.Flags().GetString("scope-id")
		subject, _ := cmd.Flags().GetString("subject-id")
		ttl, _ := cmd.Flags().GetDuration("ttl")
		req := coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: scope, SubjectID: subject, TTLSeconds: int64(ttl / time.Second)}
		if len(args) == 0 || cmd.ArgsLenAtDash() != 0 || ttl <= 0 || ttl%time.Second != 0 {
			return fail(&plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "provide scope, subject, a positive whole-second ttl and -- followed by a program"})
		}
		if _, err := coreplugin.EncodeExecutionCredentialRequest(req); err != nil {
			return fail(err)
		}
		if ctx.Err() != nil {
			return fail(executionCredentialCancelled())
		}
		grant, err := issue(ctx, req)
		if ctx.Err() != nil {
			return fail(executionCredentialCancelled())
		}
		if err != nil {
			return fail(err)
		}
		// Validate again at the launch boundary; no unvalidated credential reaches a child.
		if _, err := coreplugin.EncodeExecutionCredentialResponse(grant, req, time.Now()); err != nil {
			return fail(err)
		}
		if err := redaction.Issued.Admit(grant.Token); err != nil {
			return fail(err)
		}
		input, closeInput, err := executionCredentialInput(cmd.InOrStdin())
		if err != nil {
			return fail(&plugin.ProtocolError{Code: "INTERNAL", Message: "unable to prepare terminal input"})
		}
		defer func() { _ = closeInput() }()
		result := execproc.Run(ctx, execproc.Spec{Binary: args[0], Args: args[1:], Stdin: input, StdoutTee: cmd.OutOrStdout(), StderrTee: cmd.ErrOrStderr(), Env: executionCredentialChildEnv(inputs.Environ(), grant.Token), ReplaceEnv: true, WaitDelay: execproc.CLIWaitDelay, MaxCaptureBytes: 4096})
		// Run owns cancellation of the process group. Only then stop the input
		// pump, so terminal cleanup cannot race cancellation by delivering EOF first.
		if err := closeInput(); err != nil {
			return fail(&plugin.ProtocolError{Code: "INTERNAL", Message: "unable to finish terminal input cleanup"})
		}
		switch result.Class {
		case execproc.Success:
			return nil
		case execproc.ExitError:
			return &executionCredentialExitError{code: result.ExitCode}
		case execproc.Cancelled, execproc.Timeout:
			return fail(executionCredentialCancelled())
		default:
			return fail(&plugin.ProtocolError{Code: "INTERNAL", Message: "unable to start execution program"})
		}
	}
	return command
}

// Terminal reads stay in the foreground wrapper. The child retains execproc's
// separate process group and receives only the read end of an owned pipe.
func executionCredentialInput(input io.Reader) (io.Reader, func() error, error) {
	unchanged := func() error { return nil }
	file, ok := input.(*os.File)
	if !ok {
		return input, unchanged, nil
	}
	connection, err := file.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	terminal := false
	if err := connection.Control(func(fd uintptr) { terminal = isatty.IsTerminal(fd) }); err != nil {
		return nil, nil, err
	}
	if !terminal {
		return input, unchanged, nil
	}

	owned, err := openExecutionCredentialTerminal(file)
	if err != nil {
		return nil, nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, errors.Join(err, owned.Close())
	}
	done := make(chan struct{})
	go copyExecutionCredentialInput(writer, owned, done)
	var once sync.Once
	var closeErr error
	closeInput := func() error {
		once.Do(func() {
			// Closing these owned pollable files interrupts both a blocked terminal
			// read and a blocked pipe write. Never close the caller's stdin.
			_ = owned.Close()
			_ = writer.Close()
			<-done
			closeErr = reader.Close()
		})
		return closeErr
	}
	return reader, closeInput, nil
}

func openExecutionCredentialTerminal(input *os.File) (*os.File, error) {
	expected, err := input.Stat()
	if err != nil {
		return nil, err
	}
	// /dev/stdin and /dev/fd can duplicate an open file description instead of
	// reopening it. Find the actual character-device node so polling never
	// changes blocking flags shared by the caller's stdin/stdout/stderr.
	for _, directory := range []string{"/dev", "/dev/pts"} {
		entries, err := os.ReadDir(directory)
		if err != nil {
			continue
		}
		root, err := os.OpenRoot(directory)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, err := entry.Info()
			if err != nil || info.Mode()&os.ModeCharDevice == 0 || !os.SameFile(expected, info) {
				continue
			}
			owned, err := root.OpenFile(entry.Name(), os.O_RDONLY|syscall.O_NONBLOCK, 0)
			closeErr := root.Close()
			if err != nil {
				return nil, errors.Join(err, closeErr)
			}
			actual, err := owned.Stat()
			if err != nil {
				return nil, errors.Join(err, closeErr, owned.Close())
			}
			if !os.SameFile(expected, actual) {
				return nil, errors.Join(errors.New("terminal input changed"), closeErr, owned.Close())
			}
			if err := errors.Join(closeErr, owned.SetReadDeadline(time.Time{})); err != nil {
				return nil, errors.Join(err, owned.Close())
			}
			return owned, nil
		}
		if err := root.Close(); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("terminal input cannot be independently reopened")
}

func copyExecutionCredentialInput(writer, reader *os.File, done chan<- struct{}) {
	defer close(done)
	defer func() { _ = writer.Close() }()
	// Keep copying in Go's poller rather than a platform-specific zero-copy path.
	_, _ = io.Copy(struct{ io.Writer }{writer}, struct{ io.Reader }{reader})
}

type executionCredentialExitError struct{ code int }

func (e *executionCredentialExitError) Error() string {
	return fmt.Sprintf("execution program exited with code %d", e.code)
}
func (e *executionCredentialExitError) ExitCode() int { return e.code }
func executionCredentialCancelled() error {
	return &plugin.ProtocolError{Code: "CANCELLED", Message: "execution cancelled"}
}

// Match pluginproxy's OODA envelope, followed by the root's Error line.
// Provider text and arbitrary details are never copied into issuance diagnostics.
func renderExecutionCredentialError(cmd *cobra.Command, err error) error {
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) {
		pe = &plugin.ProtocolError{Code: "INTERNAL", Message: "execution credential request failed"}
	}
	_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(pe)
	return pe
}

func executionCredentialChildEnv(inherited []string, token string) []string {
	keys := append(coreplugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL")
	blocked := map[string]bool{}
	canonical := func(s string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(s)
		}
		return s
	}
	for _, key := range keys {
		blocked[canonical(key)] = true
	}
	env := make([]string, 0, len(inherited)+1)
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		if !blocked[canonical(key)] {
			env = append(env, entry)
		}
	}
	return append(env, coreplugin.TaskTokenEnvKey+"="+token)
}

func missingExecutionCredential(owner string) error {
	message := fmt.Sprintf("storage owner %q does not provide %s", owner, coreplugin.ExecutionCredentialCapability)
	if owner == "" {
		message = "no storage owner provides " + coreplugin.ExecutionCredentialCapability
	}
	return plugin.MissingCapability(coreplugin.ExecutionCredentialCapability, message)
}
func safeExecutionCredentialProviderError(err error, owner string) error {
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		err = &plugin.ProtocolError{Code: "INVALID_PARAMS", Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": strict.Rule}}
	}

	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		if pe.Code == "METHOD_NOT_FOUND" || pe.Code == "NOT_FOUND" && pe.ErrorKind() == "method_not_found" {
			return missingExecutionCredential(owner)
		}
		if pe.ErrorKind() == "strict_json_upgrade_required" {
			rule, _ := pe.Details["rule"].(string)
			// Only protocol constants may cross this redaction boundary.
			// An untrusted provider can otherwise hide bearer data in a rule.
			switch rule {
			case "exact_duplicate", "fold_duplicate", "field_case", "unknown_field", "invalid_utf8", "single_value", "syntax", "max_depth", "size", "destination", "conversion", "map_key_type", "custom_representation", "object", "reserved_extension":
			default:
				rule = "provider_refusal"
			}
			return &plugin.ProtocolError{Code: pe.Code, Message: "strict-json-v1 upgrade required for execution credentials", Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": rule}}
		}
		return &plugin.ProtocolError{Code: pe.Code, Message: "execution credential request refused by provider"}
	}
	return &plugin.ProtocolError{Code: "INTERNAL", Message: "execution credential provider unavailable"}
}
func requestExecutionCredential(ctx context.Context, router executionCredentialRouter, binding plugin.ComponentBinding, req coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
	empty := coreplugin.ExecutionCredentialResponse{}
	if binding.Owner == "" || !hasExecutionCredentialCapability(binding.Capabilities) {
		return empty, missingExecutionCredential(binding.Owner)
	}
	if binding.TransportKind != "stdio" {
		return empty, &plugin.ProtocolError{Code: "FORBIDDEN", Message: "execution credentials require stdio transport", Details: map[string]any{"error_kind": "task_token_transport_unsupported", "transport": binding.TransportKind}}
	}
	params, err := coreplugin.EncodeExecutionCredentialRequest(req)
	if err != nil {
		return empty, err
	}
	resp, err := router.RouteComponent(ctx, "storage", &plugin.Request{Type: plugin.TypeRequest, Component: "storage", Method: coreplugin.ExecutionCredentialMethod, Params: params, RequestID: uuid.NewString()})
	if err != nil {
		return empty, safeExecutionCredentialProviderError(err, binding.Owner)
	}
	if resp == nil {
		return empty, &plugin.ProtocolError{Code: "INTERNAL", Message: "invalid execution credential response"}
	}
	if resp.Error != nil {
		return empty, safeExecutionCredentialProviderError(resp.Error, binding.Owner)
	}
	return coreplugin.DecodeExecutionCredentialResponse(resp.Result, req, time.Now())
}

func initExecutionCredentialApp(ctx context.Context, inputs runtimepath.ProcessInputs, root, apiKey string) (*app.App, error) {
	if root == "" {
		if ctx.Err() != nil {
			return nil, executionCredentialCancelled()
		}
		application, err := initAuthApp(ctx, inputs)
		if err != nil {
			return nil, safeExecutionCredentialProviderError(err, "")
		}
		return application, nil
	}
	resolved, err := config.Resolve(root)
	if err != nil {
		return nil, safeExecutionCredentialProviderError(err, "")
	}
	discovered, err := plugin.DiscoverEnabled(root, resolved.Config, true)
	if err != nil {
		return nil, safeExecutionCredentialProviderError(err, "")
	}
	hasStorage := false
	for _, dp := range discovered {
		if c := dp.Manifest.Components.Get("storage"); c != nil && c.Enabled {
			hasStorage = true
		}
	}
	if !hasStorage {
		return nil, missingExecutionCredential("")
	}
	if ctx.Err() != nil {
		return nil, executionCredentialCancelled()
	}
	application, err := app.NewWithContext(ctx, dbPath(), root, resolved, nil, getAPIURL(), apiKey, capability.New(), false, false, explicitDBSelection(), inputs)
	if err != nil {
		return nil, safeExecutionCredentialProviderError(err, "")
	}
	return application, nil
}

func issueExecutionCredential(ctx context.Context, req coreplugin.ExecutionCredentialRequest, inputs runtimepath.ProcessInputs) (coreplugin.ExecutionCredentialResponse, error) {
	empty := coreplugin.ExecutionCredentialResponse{}
	location := projectFor(inputs)
	apiKey, _ := inputs.LookupEnv("WEFT_API_KEY")
	application, err := initExecutionCredentialApp(ctx, inputs, location.root, apiKey)
	if err != nil {
		return empty, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = application.Close()
		}
	}()
	pm := application.PluginManager()
	binding := pm.ComponentBindings("storage")[0]
	if err := binding.Validate(); err != nil {
		return empty, safeExecutionCredentialProviderError(err, "")
	}
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), []plugin.ComponentBinding{binding}, func(string) error {
		current := pm.ComponentBindings("storage")[0]
		if !binding.Same(current) {
			return errors.New("storage binding changed")
		}
		return current.Validate()
	})
	if ctx.Err() != nil {
		return empty, executionCredentialCancelled()
	}
	grant, requestErr := requestExecutionCredential(ctx, router, binding, req)
	closed = true
	closeErr := application.Close()
	if requestErr != nil {
		if location.root == "" && !hasExecutionCredentialCapability(binding.Capabilities) {
			for _, dp := range location.rejectedPlugins() {
				if declaresExecutionCredentials(dp.Manifest) {
					return empty, location.storeRefusal(credentialProjectGuidance)
				}
			}
		}
		return empty, requestErr
	}
	if closeErr != nil {
		return empty, &plugin.ProtocolError{Code: "INTERNAL", Message: "execution credential provider cleanup failed"}
	}
	return grant, nil
}
