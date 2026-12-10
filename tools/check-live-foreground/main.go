// Command check-live-foreground records evidence for operator-run Weft dispatches.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"
)

const probeBudget = 3 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "preflight" && args[0] != "live" && args[0] != "matrix") {
		return fmt.Errorf("usage: check-live-foreground {preflight|live|matrix} [flags]")
	}
	command := args[0]
	var plan launchPlan
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if command == "matrix" {
		dir := flags.String("evidence", "", "existing evidence directory")
		observed := flags.String("observed-changes", "", "JSON file with the recorded changed paths")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *dir == "" || *observed == "" {
			return fmt.Errorf("matrix requires --evidence and --observed-changes")
		}
		return rerenderMatrix(*dir, *observed)
	}
	flags.StringVar(&plan.claudeModel, "claude-model", "", "Claude model to pass to dispatch")
	flags.StringVar(&plan.codexModel, "codex-model", "", "Codex model to pass to dispatch")
	flags.DurationVar(&plan.timeout, "timeout", 3*time.Minute, "per-engine execution timeout")
	var options liveOptions
	if command == "live" {
		flags.StringVar(&options.weft, "weft", "", "absolute path to the built Weft binary")
		flags.StringVar(&options.evidence, "evidence", "", "new evidence directory")
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		// Flag errors may quote arbitrary input.
		return fmt.Errorf("invalid %s flags; see tools/check-live-foreground/README.md", command)
	}
	if command == "preflight" {
		return json.NewEncoder(out).Encode(preflight(ctx, plan, probeBudget))
	}
	return live(ctx, plan, options)
}
