package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var landCmd = &cobra.Command{Use: "land", Short: "Verify and land an ordered result queue", Args: cobra.NoArgs, RunE: unboundInvocation}

var landResumeCmd = &cobra.Command{Use: "resume", Short: "Resume a recorded land queue", Args: cobra.NoArgs, RunE: unboundInvocation}

var landHoldCmd = &cobra.Command{Use: "hold", Short: "Manage the durable deploy hold for a target", Args: cobra.NoArgs, RunE: unboundInvocation}
var landHoldSetCmd = &cobra.Command{Use: "set", Short: "Set or replace the deploy hold", Args: cobra.NoArgs, RunE: unboundInvocation}
var landHoldStatusCmd = &cobra.Command{Use: "status", Short: "Show the deploy hold", Args: cobra.NoArgs, RunE: unboundInvocation}
var landHoldReleaseCmd = &cobra.Command{Use: "release", Short: "Release the deploy hold at an expected revision", Args: cobra.NoArgs, RunE: unboundInvocation}

func init() {
	landCmd.PersistentFlags().String("root", "", "canonical initialized project directory")
	landCmd.Flags().String("queue", "", "ordered queue manifest")
	landResumeCmd.Flags().String("queue-id", "", "recorded queue identifier")
	for _, hold := range []*cobra.Command{landHoldSetCmd, landHoldStatusCmd, landHoldReleaseCmd} {
		hold.Flags().String("repository", "", "canonical repository")
		hold.Flags().String("target-ref", "", "full target ref")
		hold.Flags().String("actor", "operator", "hold actor")
	}
	landHoldSetCmd.Flags().String("reason", "", "hold reason")
	landHoldReleaseCmd.Flags().Int("expected-revision", 0, "recorded hold revision to release")
	landHoldCmd.AddCommand(landHoldSetCmd, landHoldStatusCmd, landHoldReleaseCmd)
	landCmd.AddCommand(landResumeCmd, landHoldCmd)
	rootCmd.AddCommand(landCmd)
}

func runLand(cmd *cobra.Command, args []string, inputs runtimepath.Inputs) (resultErr error) {
	root, _ := cmd.Flags().GetString("root")
	if canonical, err := filepath.EvalSymlinks(root); err != nil || !filepath.IsAbs(root) || canonical != root {
		return errors.New("--root must be a canonical absolute project directory")
	}
	info, err := os.Stat(filepath.Join(root, ".weft"))
	if err != nil || !info.IsDir() {
		return errors.New("--root must identify an initialized project")
	}
	resume := cmd == landResumeCmd
	key, _ := cmd.Flags().GetString("from-ingress")
	if cmd == landCmd {
		if cmd.Flags().Changed("queue") == cmd.Flags().Changed("from-ingress") {
			return errors.New("specify exactly one of --queue or --from-ingress")
		}
		if key == "" {
			for _, name := range []string{"from-ingress", "review-ref", "repository", "target-ref", "git-provider", "verification-provider"} {
				if cmd.Flags().Changed(name) {
					return errors.New("--" + name + " requires a nonempty --from-ingress key")
				}
			}
		}
	}
	var id string
	var manifest landqueue.Manifest
	if resume {
		id, _ = cmd.Flags().GetString("queue-id")
		if id == "" {
			return errors.New("--queue-id is required")
		}
	} else if cmd == landCmd && key == "" {
		queue, _ := cmd.Flags().GetString("queue")
		if queue == "" {
			return errors.New("--queue is required")
		}
		id, err = landqueue.NewID()
		if err != nil {
			return err
		}
		manifest, err = readLandManifest(queue, root)
		if err != nil {
			return landError(cmd, id, landqueue.Refused, landqueue.Invalid, err, "supply a valid queue manifest")
		}
		if len(manifest.Items) == 0 {
			return landError(cmd, id, landqueue.Empty, landqueue.EmptyQueue, nil, "supply at least one result")
		}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The queue project can differ from the project enrolled during CLI startup.
	ctx, finish, err := maintenance.StartHost(ctx, root, "land-queue", inputs)
	if err != nil {
		return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "check runtime maintenance admission")
	}
	defer func() { resultErr = joinLandError(resultErr, finish()) }()
	layout, err := inputs.ResolveForProject(ctx, root)
	if err != nil {
		return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the runtime directory")
	}
	if err = runtimepath.EnsurePrivateDirectory(layout.Landing()); err != nil {
		return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the runtime directory")
	}
	dir, err := os.OpenRoot(layout.Landing())
	if err != nil {
		return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the journal directory")
	}
	defer func() { _ = dir.Close() }()
	var store ingress.Store
	if !resume && (cmd != landCmd || key != "") {
		repo, err := executor.WorktreeCommonDirectory(ctx, root)
		if err != nil {
			return landIngressError(cmd, err)
		}
		store = ingress.Store{Layout: layout, Project: root, Repository: repo}
		if cmd != landCmd {
			return runIngress(ctx, cmd, args, inputs, dir, store)
		}
		if manifest, err = importManifest(cmd, store, key); err != nil {
			return err
		}
		id = store.JournalID(key)
		release, err := ingress.Lock(ctx, dir, "import-"+id)
		if err != nil {
			return landIngressError(cmd, err)
		}
		defer release()
	}
	j := landqueue.NewJournal(id, manifest)
	if resume {
		if j, err = landqueue.Load(dir, id, root); err != nil {
			return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the recorded queue")
		}
	}
	unlock, err := landqueue.Lock(ctx, dir, j.Manifest.Scope)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return landError(cmd, id, landqueue.Stopped, landqueue.Interrupted, err, "resume the journal when ready")
		case errors.Is(err, context.DeadlineExceeded):
			return landError(cmd, id, landqueue.Refused, landqueue.Busy, err, "retry after the active queue exits")
		default:
			return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the journal directory")
		}
	}
	defer unlock()
	if key != "" {
		if err := checkImport(ctx, cmd, inputs, dir, store, j); err != nil {
			return err
		}
	}
	if resume {
		if j, err = landqueue.Load(dir, id, root); err != nil {
			return landError(cmd, id, landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the recorded queue")
		}
	}
	var loader app.ReviewStopLoader
	if j.ReviewIngress != "" {
		repo, err := executor.WorktreeCommonDirectory(ctx, root)
		if err != nil {
			return landIngressError(cmd, err)
		}
		store = ingress.Store{Layout: layout, Project: root, Repository: repo}
		if len(j.Manifest.Items) != 1 || j.Manifest.Items[0].Key != j.ReviewIngress || j.ID != store.JournalID(j.ReviewIngress) {
			return landIngressError(cmd, ingress.ErrRefused)
		}
		loader = func(ctx context.Context, item landqueue.Item) (ingress.Candidate, error) {
			c, err := proveImport(ctx, inputs, store, item)
			if err == nil && c.Kind != executor.TerminalReportEscalate {
				return c, ingress.ErrRefused
			}
			return c, err
		}
	}
	coordinator, closeProviders, err := app.OpenLandRuntime(j, loader)
	if err != nil {
		return landError(cmd, id, landqueue.Refused, landqueue.ProviderUnavailable, err, "configure the active storage owner with "+wire.LandSettlementCapability+" and the recorded Git and verification providers")
	}
	defer func() { resultErr = joinLandError(resultErr, closeProviders()) }()
	coordinator.Ports.CheckHold = landqueue.NewHoldStore(dir).Check
	return emitLandReport(cmd.OutOrStdout(), coordinator.Run(ctx, dir, j))
}

func runLandHold(cmd *cobra.Command, inputs runtimepath.Inputs) error {
	root, _ := cmd.Flags().GetString("root")
	if canonical, err := filepath.EvalSymlinks(root); err != nil || !filepath.IsAbs(root) || canonical != root {
		return errors.New("--root must be a canonical absolute project directory")
	}
	if info, err := os.Stat(filepath.Join(root, ".weft")); err != nil || !info.IsDir() {
		return errors.New("--root must identify an initialized project")
	}
	repository, _ := cmd.Flags().GetString("repository")
	targetRef, _ := cmd.Flags().GetString("target-ref")
	scope := wire.GitLandScope{Project: root, Repository: repository, TargetRef: targetRef}
	raw, err := json.Marshal(wire.GitLandReadTargetRequest{Scope: scope})
	if err != nil {
		return err
	}
	if _, err = wire.DecodeGitLandReadTargetRequest(raw); err != nil {
		return errors.New("--repository and --target-ref must name a valid canonical target")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, finish, err := maintenance.StartHost(ctx, root, "land-queue", inputs)
	if err != nil {
		return err
	}
	defer func() { _ = finish() }()
	layout, err := inputs.ResolveForProject(ctx, root)
	if err != nil {
		return err
	}
	if err = runtimepath.EnsurePrivateDirectory(layout.Landing()); err != nil {
		return err
	}
	dir, err := os.OpenRoot(layout.Landing())
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	holds := landqueue.NewHoldStore(dir)
	var hold landqueue.HoldStatus
	switch cmd {
	case landHoldSetCmd:
		reason, _ := cmd.Flags().GetString("reason")
		actor, _ := cmd.Flags().GetString("actor")
		hold, err = holds.Set(ctx, scope, reason, actor)
	case landHoldReleaseCmd:
		expected, _ := cmd.Flags().GetInt("expected-revision")
		hold, err = holds.Release(ctx, scope, expected)
	default:
		hold, err = holds.Status(scope)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(hold)
}

func joinLandError(first, teardown error) error {
	if teardown == nil {
		return first
	}
	if first != nil {
		return errors.Join(first, teardown)
	}
	// The already emitted queue result remains authoritative.
	fmt.Fprintln(os.Stderr, teardown)
	return nil
}

func readLandManifest(path, root string) (landqueue.Manifest, error) {
	file, err := os.Open(path)
	if err != nil {
		return landqueue.Manifest{}, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, landqueue.ManifestLimit+1))
	if err != nil {
		return landqueue.Manifest{}, err
	}
	return landqueue.DecodeManifest(raw, root)
}

func landError(cmd *cobra.Command, id string, outcome landqueue.Outcome, reason landqueue.Reason, err error, remedy string) error {
	failure := &landqueue.Failure{Outcome: outcome, Reason: reason, NextStep: remedy}
	if err != nil {
		failure.Detail = err.Error()
	}
	report := landqueue.Report{QueueID: id, Items: []landqueue.ItemResult{}}
	report.Finish(outcome, failure)
	return emitLandReport(cmd.OutOrStdout(), report)
}

func emitLandReport(out io.Writer, report landqueue.Report) error {
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if report.ExitCode() == 0 {
		return nil
	}
	return report
}
