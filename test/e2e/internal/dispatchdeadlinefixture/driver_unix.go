//go:build unix

package dispatchdeadlinefixture

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
)

type DriverResult struct {
	Error, ErrorKind          string
	Deadline                  bool
	Elapsed                   int64
	RunID, Submission, Source string
	Found, TerminalConfirmed  bool
	Result                    *dispatch.ResultReference
}

func RunDriver(path string) (resultErr error) {
	c, err := ReadConfig(path)
	if err != nil {
		return err
	}
	if err := EnrollSelf(c, "driver_ready"); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	plugin.DeclareHostPersistent()
	resolved, err := config.Resolve(c.Root)
	if err != nil {
		return err
	}
	application, err := app.NewWithContext(app.WithCanonicalStorePolicy(ctx, true), c.DB, c.Root, resolved, nil, "", "", capability.New(), true, false, true)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, application.Close()) }()
	selected, ok := application.PluginManager().GetPlugin("weft-local")
	if !ok || selected.Discovered.Source != plugin.SourceProject {
		return fmt.Errorf("project relay not selected: %+v", selected)
	}
	service := application.DaemonTool().ForegroundDispatchServiceWithOptions(nil, mcp.DispatchServiceOptions{PreparationTimeout: 2 * time.Second})
	lifecycle := pluginruntime.NewProtocolDispatchLifecycle(application.DaemonComponentRouter())
	control, err := OpenControl(c.DriverControl, true, nil)
	if err != nil {
		return err
	}
	defer control.Close()
	return ServeControl(ctx, control, func(call context.Context, command Message) (any, error) {
		switch command.Op {
		case "ready":
			return DriverResult{Source: selected.Discovered.Source}, nil
		case "lookup":
			lookup, stop := context.WithTimeout(call, 4*time.Second)
			defer stop()
			started := time.Now()
			task, err := lifecycle.Get(lookup, c.Task)
			result := DriverResult{Elapsed: time.Since(started).Nanoseconds(), Deadline: errors.Is(err, context.DeadlineExceeded), Found: task != nil}
			if err != nil {
				result.Error = err.Error()
			}
			return result, nil
		case "dispatch_pool", "dispatch_adhoc":
			placement := "pool"
			if command.Op == "dispatch_adhoc" {
				placement = "adhoc"
			}
			if err := Record(c.Log, Event{Kind: "dispatch_started", Detail: placement}); err != nil {
				return nil, err
			}
			started := time.Now()
			outcome, err := service.Dispatch(call, dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{AdmissionKey: command.Key, TaskID: c.Task, Root: c.Root, Executor: "deadline-codex"}})
			result := DriverResult{Elapsed: time.Since(started).Nanoseconds(), Deadline: errors.Is(err, context.DeadlineExceeded), RunID: outcome.RunID, Result: outcome.Result}
			if err != nil {
				result.Error = err.Error()
				var protocolError *transport.ProtocolError
				if errors.As(err, &protocolError) {
					result.ErrorKind = protocolError.ErrorKind()
				}
			}
			if outcome.Queue != nil {
				result.RunID = outcome.Queue.RunID
				result.Submission = fmt.Sprint(outcome.Queue.SubmissionOutcome)
			}
			if outcome.Observation != nil {
				result.TerminalConfirmed = outcome.Observation.Terminal.Confirmed
			}
			if err := Record(c.Log, Event{Kind: "dispatch_returned", Detail: result.Error}); err != nil {
				return nil, err
			}
			return result, nil
		case "stop":
			return nil, nil
		default:
			return nil, fmt.Errorf("unknown driver command %q", command.Op)
		}
	})
}
