package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/taskevents"
)

type taskWatchSubscriber interface {
	taskevents.Subscriber
}

type taskWatchConfig struct {
	ValidateBindings func() error
	TaskID           string
	Timeout          time.Duration
	Subscriber       taskWatchSubscriber
	StatusQuerier    mcp.TaskStatusQuerier
	Out              io.Writer
}

var (
	taskWatchSubscriberFactory = newTaskWatchSubscriber
	taskWatchStatusFactory     = newTaskWatchStatusQuerier
	// taskWatchDaemonInvokeSource builds the daemon-component invoke closure
	// both task-watch clients route through. It is a package var so tests can
	// substitute a fake invoker and assert routing (method names) without
	// booting a full App.
	taskWatchDaemonInvokeSource = newTaskWatchDaemonInvoke
)

func init() {
	pluginproxy.RegisterStaticSubcommand("tasks", tasksWatchCmd)
}

var tasksWatchCmd = newTasksWatchCommand()

func newTasksWatchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "watch <task-id>",
		Short: "Wait for a task to reach a terminal state (remote daemon provider only)",
		Long: "Wait for a task to reach a terminal state. Use --snapshot for a single JSON execution status.\n\n" +
			"This requires an active daemon provider that serves task status. Streaming also uses\n" +
			"lifecycle events (the daemon methods `status` and `event_poll`); a remote daemon\n" +
			"provider does, the bundled weft-local provider does not. On a purely local\n" +
			"project the command fails closed. Use `weft tasks get --task-id <id>` to\n" +
			"poll the task's status and `weft worker logs <worker-id>` for a local\n" +
			"worker's progress instead.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			timeout, _ := cmd.Flags().GetDuration("timeout")
			snapshot, _ := cmd.Flags().GetBool("snapshot")
			if snapshot {
				verbosity, _ := cmd.Flags().GetString("verbosity")
				return runTaskWatchSnapshot(cmd, args[0], timeout, verbosity)
			}
			if cmd.Flags().Changed("verbosity") {
				return fmt.Errorf("--verbosity requires --snapshot")
			}
			subscriber, err := taskWatchSubscriberFactory()
			if err != nil {
				return err
			}
			if closer, ok := subscriber.(io.Closer); ok {
				defer func() { _ = closer.Close() }()
			}

			statusQuerier, err := taskWatchStatusFactory()
			if err != nil {
				return err
			}

			var validateBindings func() error
			if cliApp != nil {
				router := cliApp.DaemonComponentRouter()
				validateBindings = func() error { return router.ValidateBindings("task watch") }
			}
			return runTaskWatch(cmd.Context(), taskWatchConfig{
				ValidateBindings: validateBindings,
				TaskID:           args[0],
				Timeout:          timeout,
				Subscriber:       subscriber,
				StatusQuerier:    statusQuerier,
				Out:              cmd.OutOrStdout(),
			})
		},
	}
	cmd.Flags().Duration("timeout", 30*time.Minute, "maximum time to wait before exiting")
	cmd.Flags().Bool("snapshot", false, "print a single execution status report as JSON")
	cmd.Flags().String("verbosity", "default", "snapshot output verbosity (default, verbose, quiet)")
	return cmd
}

func runTaskWatchSnapshot(cmd *cobra.Command, taskID string, timeout time.Duration, verbosity string) error {
	if strings.TrimSpace(taskID) == "" {
		return fmt.Errorf("task ID is required")
	}
	if timeout <= 0 {
		return fmt.Errorf("timeout must be greater than zero")
	}
	switch verbosity {
	case "default", "verbose", "quiet":
	default:
		return fmt.Errorf("invalid snapshot verbosity %q: use default, verbose, or quiet", verbosity)
	}
	invoke, err := taskWatchDaemonInvokeSource()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()
	result, err := mcp.ReadTaskExecutionSnapshot(ctx, taskID, executor.ParseVerbosity(verbosity),
		mcp.NewProtocolTaskStatusQuerier(invoke), mcp.NewProtocolMetricsQuerier(invoke))
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

func runTaskWatch(parent context.Context, cfg taskWatchConfig) error {
	if cfg.TaskID == "" {
		return fmt.Errorf("task ID is required")
	}
	if cfg.Timeout <= 0 {
		return fmt.Errorf("timeout must be greater than zero")
	}
	if cfg.Subscriber == nil {
		return fmt.Errorf("task watch unavailable: no event subscriber configured")
	}
	if cfg.StatusQuerier == nil {
		return fmt.Errorf("task watch unavailable: no status querier configured")
	}
	if cfg.Out == nil {
		cfg.Out = io.Discard
	}

	ctx, cancel := context.WithTimeout(parent, cfg.Timeout)
	defer cancel()

	renderer := taskWatchRenderer{out: cfg.Out}

	// Subscribe BEFORE the initial status fetch to close a fetch-vs-subscribe
	// race: if the task reaches a terminal state in the window between the
	// initial fetch and the subscription, the terminal event is published
	// before we are listening and `weft tasks watch` hangs until timeout.
	// Subscribing first guarantees the terminal transition lands on the
	// event channel. The renderer dedupes unchanged status, so rendering the
	// initial fetch and then re-rendering the same status from an event
	// refresh is harmless (no duplicate output, no double-terminal).
	if cfg.ValidateBindings != nil {
		if err := cfg.ValidateBindings(); err != nil {
			return err
		}
	}
	cfg.Subscriber.Subscribe(cfg.TaskID)

	status, err := cfg.StatusQuerier.GetTaskStatus(ctx, cfg.TaskID)
	if err != nil {
		return fmt.Errorf("watch task %s: initial status: %w", cfg.TaskID, err)
	}
	if done, err := renderer.render(status); done || err != nil {
		return err
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if cfg.ValidateBindings != nil {
				if err := cfg.ValidateBindings(); err != nil {
					return err
				}
			}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("timed out waiting for task %s after %s", cfg.TaskID, cfg.Timeout)
			}
			return ctx.Err()
		case evt, ok := <-cfg.Subscriber.Events():
			if !ok {
				return fmt.Errorf("task watch stopped before task %s reached a terminal state", cfg.TaskID)
			}
			if evt.TaskID != cfg.TaskID {
				continue
			}

			status, err := cfg.StatusQuerier.GetTaskStatus(ctx, cfg.TaskID)
			if err != nil {
				return fmt.Errorf("watch task %s: refresh status: %w", cfg.TaskID, err)
			}
			if done, err := renderer.render(status); done || err != nil {
				return err
			}
		}
	}
}

type taskWatchRenderer struct {
	out             io.Writer
	lastStatus      string
	lastProgressPct *int
	lastMessage     string
}

func (r *taskWatchRenderer) render(status *mcp.TaskStatusResult) (bool, error) {
	if status == nil {
		return false, fmt.Errorf("empty task status response")
	}

	if status.Status != r.lastStatus {
		_, _ = fmt.Fprintf(r.out, "Task %s status: %s\n", status.TaskID, status.Status)
		r.lastStatus = status.Status
	}

	if status.ProgressPercentage != nil || strings.TrimSpace(status.ProgressMessage) != "" {
		if !sameOptionalInt(r.lastProgressPct, status.ProgressPercentage) || r.lastMessage != status.ProgressMessage {
			pct := "?"
			if status.ProgressPercentage != nil {
				pct = fmt.Sprintf("%d", *status.ProgressPercentage)
			}
			message := strings.TrimSpace(status.ProgressMessage)
			if message == "" {
				_, _ = fmt.Fprintf(r.out, "Progress: %s%%\n", pct)
			} else {
				_, _ = fmt.Fprintf(r.out, "Progress: %s%% - %s\n", pct, message)
			}
			r.lastProgressPct = cloneOptionalInt(status.ProgressPercentage)
			r.lastMessage = status.ProgressMessage
		}
	}

	switch status.Status {
	case "completed":
		if strings.TrimSpace(status.Output) != "" {
			_, _ = fmt.Fprintf(r.out, "Task %s completed: %s\n", status.TaskID, strings.TrimSpace(status.Output))
		} else {
			_, _ = fmt.Fprintf(r.out, "Task %s completed\n", status.TaskID)
		}
		return true, nil
	case "failed", "cancelled", "escalated":
		reason := strings.TrimSpace(status.Reason)
		if reason == "" {
			reason = strings.TrimSpace(status.Output)
		}
		if reason != "" {
			return true, fmt.Errorf("task %s %s: %s", status.TaskID, status.Status, reason)
		}
		return true, fmt.Errorf("task %s %s", status.TaskID, status.Status)
	default:
		return false, nil
	}
}

func sameOptionalInt(a, b *int) bool {
	switch {
	case a == nil && b == nil:
		return true
	case a == nil || b == nil:
		return false
	default:
		return *a == *b
	}
}

func cloneOptionalInt(v *int) *int {
	if v == nil {
		return nil
	}
	value := *v
	return &value
}

// taskWatchDaemonInvokeRefusal builds the refusal returned when the active
// daemon provider does not serve the task-watch methods. hasCloudCapability is
// the selected daemon owner's cloud fleet declaration: when true routing proceeds.
// providerName is the active daemon owner; an empty name renders "none
// configured" per DaemonProviderName's contract, never an invented name. It is
// a pure function so the local-provider case (AC2) is testable without booting
// plugins.
func taskWatchDaemonInvokeRefusal(hasCloudCapability bool, providerName string) error {
	if hasCloudCapability {
		return nil
	}
	if providerName == "" {
		providerName = "none configured"
	}
	return fmt.Errorf(
		"task watch unavailable: the active daemon provider (%s) does not serve task status and lifecycle events "+
			"(daemon methods `%s`, `%s`); poll `weft tasks get --task-id <id>` for the task's status and use "+
			"`weft worker logs <worker-id>` for a local worker's progress",
		providerName, mcp.DaemonMethodStatus(), mcp.DaemonMethodEventPoll())
}

// newTaskWatchDaemonInvoke validates that a daemon provider which serves the
// task-watch methods is active and returns the host -> stdio -> plugin invoke
// closure the task-watch clients route through.
//
// Both task-watch clients reach daemon methods that a LOCAL provider does not
// serve — `event_poll` (task lifecycle events) and `status` (task status). The
// bundled weft-local daemon provider advertises ONLY `enqueue`, so routing
// them to it would surface a plugin METHOD_NOT_SUPPORTED; requiring the selected
// daemon owner to declare a cloud worker fleet builds these clients when that
// provider is active. In a local-only install this fails closed with an
// explicit refusal naming the missing capability and the local alternative
// BEFORE any subscribe. The plugin owns the remote endpoints, auth, and tenant
// scoping; core only routes to neutral protocol-backed clients. See
// docs/architecture/daemon-stdio-protocol.md.
func newTaskWatchDaemonInvoke() (mcp.DaemonInvoke, error) {
	if cliApp == nil {
		return nil, fmt.Errorf("task watch unavailable: application is not initialized")
	}
	return newTaskWatchDaemonInvokeFor(cliApp)
}

// taskWatchHost is the slice of the App the task-watch precondition reads. It
// exists so the precondition can be driven with a real capability registry and
// component router in a test without booting an App.
type taskWatchHost interface {
	CapabilityRegistry() *capability.Registry
	DaemonComponentRouter() *plugin.ComponentRouter
}

func newTaskWatchDaemonInvokeFor(host taskWatchHost) (mcp.DaemonInvoke, error) {
	router, err := app.ResolveDaemonRouting(host.DaemonComponentRouter())
	if err != nil {
		return nil, err
	}
	mode, err := app.ResolveDaemonOwner(router, "")
	if err != nil {
		return nil, err
	}
	providerName := ""
	if router != nil {
		providerName = router.DaemonProviderName()
	}
	if err := taskWatchDaemonInvokeRefusal(mode.RemoteFleet, providerName); err != nil {
		return nil, err
	}
	if router == nil || !router.HasDaemonProvider() {
		return nil, fmt.Errorf("task watch unavailable: no daemon component is configured")
	}

	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		resp, err := router.RouteDaemon(ctx, &plugin.Request{
			Type:      plugin.TypeRequest,
			Component: "daemon",
			Method:    method,
			Params:    params,
			RequestID: uuid.NewString(),
		})
		if err != nil {
			return nil, err
		}
		return daemonproto.DecodeDaemonResponse(method, resp)
	}, nil
}

func newTaskWatchSubscriber() (taskWatchSubscriber, error) {
	// Stream remote task lifecycle events over the daemon component instead of
	// constructing a direct remote HTTP client; the plugin owns the remote endpoint,
	// auth, and tenant scoping.
	invoke, err := taskWatchDaemonInvokeSource()
	if err != nil {
		return nil, err
	}
	return mcp.NewProtocolEventSubscriber(invoke), nil
}

func newTaskWatchStatusQuerier() (mcp.TaskStatusQuerier, error) {
	invoke, err := taskWatchDaemonInvokeSource()
	if err != nil {
		return nil, err
	}
	return mcp.NewProtocolTaskStatusQuerier(invoke), nil
}
