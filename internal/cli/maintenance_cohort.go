package cli

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func maintenanceCommandScope(cmd *cobra.Command, root, role string, inputs ...runtimepath.Inputs) (func(), error) {
	previous := cmd.Context()
	ctx, finish, err := maintenance.StartHost(previous, root, role, inputs...)
	if err != nil {
		return nil, err
	}
	cmd.SetContext(ctx)
	retainCommandExitScope(finish)
	return func() { cmd.SetContext(previous); finishMaintenanceScope(finish) }, nil
}
func finishMaintenanceScope(finish func() error) {
	if err := finish(); err != nil {
		slog.Error("maintenance cohort close failed", "error", err)
	}
}

type commandCohortKey struct{}

// Retain pre-run enrollment through the command body, including commands that
// manage their own owners. Returned errors join owners before finishing, just as
// the normal post-run path does; non-returning failures remain unproven.
func retainMaintenanceCommand(cmd *cobra.Command, root string, inputs ...runtimepath.Inputs) error {
	previous := cmd.Context()
	ctx, finish, err := maintenance.StartHost(previous, root, "command", inputs...)
	if err != nil {
		return err
	}
	pre, run, post := cmd.PreRunE, cmd.RunE, cmd.PostRunE
	var once sync.Once
	var finishErr error
	end := func() error {
		once.Do(func() {
			cmd.PreRunE, cmd.RunE, cmd.PostRunE = pre, run, post
			cmd.SetContext(previous)
			finishErr = finish()
		})
		return finishErr
	}
	// Cobra omits post-run hooks on an error. The returned handler has joined
	// its work, so use the same owner cleanup as the successful post-run path.
	wrap := func(handler func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
		if handler == nil {
			return nil
		}
		return func(command *cobra.Command, args []string) error {
			err := handler(command, args)
			if err != nil {
				if closeErr := closeApp(command, args); closeErr != nil {
					return errors.Join(err, closeErr)
				}
			}
			return err
		}
	}
	cmd.PreRunE, cmd.RunE, cmd.PostRunE = wrap(pre), wrap(run), wrap(post)
	cmd.SetContext(context.WithValue(ctx, commandCohortKey{}, end))
	retainCommandExitScope(end)
	return nil
}
func closeMaintenanceCommand(cmd *cobra.Command) error {
	if cmd == nil || cmd.Context() == nil {
		return nil
	}
	finish, _ := cmd.Context().Value(commandCohortKey{}).(func() error)
	if finish == nil {
		return nil
	}
	return finish()
}

// Cobra retains inherited contexts on leaf commands between Execute calls. Keep
// each invocation's cohort context out of the next invocation, while preserving
// contexts explicitly supplied by the embedder before execution.
func preserveCommandContexts(root *cobra.Command) func() {
	type savedContext struct {
		command *cobra.Command
		ctx     context.Context
	}
	var saved []savedContext
	var visit func(*cobra.Command)
	visit = func(command *cobra.Command) {
		saved = append(saved, savedContext{command, command.Context()})
		for _, child := range command.Commands() {
			visit(child)
		}
	}
	visit(root)
	return func() {
		for _, entry := range saved {
			entry.command.SetContext(entry.ctx)
		}
	}
}
