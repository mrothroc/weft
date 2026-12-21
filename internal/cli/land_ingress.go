package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var landAutoCmd = &cobra.Command{
	Use: "auto-enqueue on|off|status", Short: "Control automatic result collection for this repository (default off)",
	ValidArgs: []string{"on", "off", "status"}, Args: cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs), RunE: unboundInvocation,
}
var landInboxCmd = &cobra.Command{Use: "inbox", Short: "List pending results and their landing journals", Args: cobra.NoArgs, RunE: unboundInvocation}
var landEnqueueCmd = &cobra.Command{Use: "enqueue", Short: "Collect an ad hoc result for independent review", Args: cobra.NoArgs, RunE: unboundInvocation}

func init() {
	landEnqueueCmd.Flags().String("run-id", "", "ad hoc run identifier")
	landEnqueueCmd.Flags().Int("attempt", 0, "positive run attempt")
	landCmd.AddCommand(landAutoCmd, landInboxCmd, landEnqueueCmd)
	flags := landCmd.Flags()
	flags.String("from-ingress", "", "pending item key (instead of --queue)")
	flags.String("review-ref", "", "independent review ID (human acceptance required for a review stop)")
	flags.String("repository", "", "canonical repository for the pending result")
	flags.String("target-ref", "", "full target ref for the pending result")
	flags.String("git-provider", "", "Git provider for the pending result")
	flags.String("verification-provider", "", "verification provider for the pending result")
}

func runIngress(ctx context.Context, cmd *cobra.Command, args []string, inputs runtimepath.Inputs, dir *os.Root, s ingress.Store) error {
	out := json.NewEncoder(cmd.OutOrStdout())
	switch cmd {
	case landAutoCmd:
		enabled := args[0] == "on"
		var err error
		if args[0] == "status" {
			enabled, err = s.Enabled()
		} else {
			err = s.Set(ctx, enabled)
		}
		if err != nil {
			return landIngressError(cmd, err)
		}
		return out.Encode(map[string]bool{"enabled": enabled})
	case landInboxCmd:
		items, err := s.List()
		if err != nil {
			return landIngressError(cmd, err)
		}
		rows := make([]inboxRow, 0, len(items))
		for _, item := range items {
			row, err := describeIngress(dir, s, item)
			if err != nil {
				return landIngressError(cmd, err)
			}
			rows = append(rows, row)
		}
		return out.Encode(rows)
	default:
		id, _ := cmd.Flags().GetString("run-id")
		attempt, _ := cmd.Flags().GetInt("attempt")
		if id == "" || attempt <= 0 {
			return errors.New("--run-id and a positive --attempt are required")
		}
		c, err := dispatch.FrozenDelivery(ctx, inputs, s, id, attempt)
		if err != nil {
			return landIngressError(cmd, err)
		}
		item, err := s.Insert(ctx, c)
		if err != nil {
			return landIngressError(cmd, err)
		}
		return out.Encode(item)
	}
}

func landIngressError(cmd *cobra.Command, err error) error {
	switch ingress.Reason(err) {
	case ingress.Busy:
		return landError(cmd, "", landqueue.Refused, landqueue.Busy, err, "retry after the active writer exits")
	case ingress.Refused:
		return landError(cmd, "", landqueue.Refused, landqueue.MissingEngineEvidence, err, "inspect the selected run and retained branch")
	default:
		return landError(cmd, "", landqueue.Stopped, landqueue.JournalUnavailable, err, "inspect the ingress store")
	}
}

type inboxRow struct {
	ingress.Item
	RequiresAcceptance bool                 `json:"requires_human_acceptance,omitempty"`
	Acceptance         *wire.LandAcceptance `json:"acceptance,omitempty"`
	Guidance           string               `json:"guidance,omitempty"`
	QueueID            string               `json:"queue_id,omitempty"`
	Status             string               `json:"landing_status,omitempty"`
}

func describeIngress(dir *os.Root, s ingress.Store, item ingress.Item) (inboxRow, error) {
	row := inboxRow{Item: item, RequiresAcceptance: item.Kind == executor.TerminalReportEscalate}
	if row.RequiresAcceptance {
		row.Guidance = "Review the full base..head and supply the human code attest_task --accept-review-stop result via --review-ref"
		if item.TaskID == "" || item.SourceRoot != s.Project {
			row.Guidance = "Import requires a task-backed result from the landing project"
		}
	}
	j, err := landqueue.Load(dir, s.JournalID(item.Key), s.Project)
	if errors.Is(err, os.ErrNotExist) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	items := j.Manifest.Items
	if len(items) != 1 || items[0].Key != item.Key || items[0].Source != item.Source ||
		items[0].Run == nil || items[0].Run.ID != item.RunID || items[0].Run.Attempt != item.Attempt {
		return row, errors.New("mismatched ingress journal")
	}
	row.Acceptance = j.Items[0].Admission.Acceptance
	if row.Acceptance != nil {
		row.Guidance = "Human acceptance pinned in the landing journal"
	}
	row.QueueID, row.Status = j.ID, "imported"
	if j.Items[0].Settlement != nil {
		row.Status = j.Items[0].Settlement.Disposition
	}
	return row, nil
}

// importManifest never transfers admission. In particular a review stop
// supplies no successful receipt, even if a review reference is provided.
func importManifest(cmd *cobra.Command, s ingress.Store, key string) (landqueue.Manifest, error) {
	var none landqueue.Manifest
	item, err := s.Load(key)
	if err != nil {
		return none, landError(cmd, "", landqueue.Refused, landqueue.Invalid, err, "inspect land inbox")
	}
	if item.Kind == executor.TerminalReportEscalate && item.TaskID == "" {
		return none, landError(cmd, "", landqueue.Refused, landqueue.MissingEngineEvidence,
			errors.New("review stop has no task binding"), "use a task-backed result")
	}
	get := func(name string) string { v, _ := cmd.Flags().GetString(name); return v }
	review := get("review-ref")
	if strings.TrimSpace(review) == "" {
		return none, landError(cmd, "", landqueue.Refused, landqueue.MissingReviewVerdict, nil, "supply --review-ref for an independent review (review stops require human code attest_task --accept-review-stop)")
	}
	entry := landqueue.Item{Key: key, Source: item.Source, Run: &landqueue.RunReference{ID: item.RunID, Attempt: item.Attempt}, ReviewRef: review}
	// A task result reviewed by an independent task-scoped attestation is only
	// admitted when the item pins the attested task and review. Items without a
	// task keep their owner-free shape.
	if item.TaskID != "" {
		pin, err := json.Marshal(map[string]string{"task_id": item.TaskID, "review_ref": review})
		if err != nil {
			return none, landError(cmd, "", landqueue.Refused, landqueue.Invalid, err, "check the task and review identifiers")
		}
		entry.OwnerInput = pin
	}
	m := landqueue.Manifest{
		Version: 1, Scope: wire.GitLandScope{Project: s.Project, Repository: get("repository"), TargetRef: get("target-ref")},
		GitProvider: get("git-provider"), VerificationProvider: get("verification-provider"),
		Items: []landqueue.Item{entry},
	}
	raw, err := json.Marshal(m)
	if err == nil {
		m, err = landqueue.DecodeManifest(raw, s.Project)
	}
	if err != nil {
		return none, landError(cmd, "", landqueue.Refused, landqueue.Invalid, err, "check target and provider flags")
	}
	return m, nil
}

// Both the item import lock and the ordinary target lock are held. A
// previous import owns this journal even after its source has been retired.
func checkImport(ctx context.Context, cmd *cobra.Command, inputs runtimepath.Inputs, dir *os.Root, s ingress.Store, j *landqueue.Journal) error {
	previous, err := landqueue.Load(dir, j.ID, s.Project)
	if err == nil {
		if reflect.DeepEqual(previous.Manifest, j.Manifest) {
			return landError(cmd, j.ID, landqueue.Refused, landqueue.Invalid, errors.New("already imported"), "use land resume --queue-id "+j.ID)
		}
		return landError(cmd, j.ID, landqueue.Refused, landqueue.Invalid, errors.New("conflicting import"), "inspect the existing journal")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return landIngressError(cmd, err)
	}
	entry := j.Manifest.Items[0]
	c, err := proveImport(ctx, inputs, s, entry)
	if err != nil {
		return landIngressError(cmd, err)
	}
	if c.Kind == executor.TerminalReportEscalate {
		j.ReviewIngress = entry.Key
	}
	return nil
}

func proveImport(ctx context.Context, inputs runtimepath.Inputs, s ingress.Store, entry landqueue.Item) (ingress.Candidate, error) {
	c, err := dispatch.FrozenDelivery(ctx, inputs, s, entry.Run.ID, entry.Run.Attempt)
	if err != nil {
		return c, err
	}
	if c.SourceRoot != s.Project || c.Source != entry.Source {
		return c, ingress.ErrRefused
	}
	proven, err := s.Prove(ctx, c)
	if err != nil {
		return c, err
	}
	saved, err := s.Load(entry.Key)
	if err != nil {
		return c, err
	}
	if !reflect.DeepEqual(proven, saved) {
		return c, ingress.ErrRefused
	}
	return c, nil
}
