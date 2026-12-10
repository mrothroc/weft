package executor

import (
	"context"
	"errors"
	"path/filepath"
)

// FleetRetentionReason records the fleet settlement condition still missing.
type FleetRetentionReason string

func (reason FleetRetentionReason) Error() string { return string(reason) }

const (
	fleetTerminalUnconfirmed    FleetRetentionReason = "terminal_delivery_unconfirmed"
	fleetPublicationUnconfirmed FleetRetentionReason = "git_publication_unconfirmed"
	fleetDrainUnproven          FleetRetentionReason = "process_drain_unproven"
	fleetClearancePending       FleetRetentionReason = "recovery_clearance_pending"
)

type fleetPublicationFailure struct {
	Code  string `json:"code"`
	Phase string `json:"phase"`
}

// The worktree record owns this intent. Receipt and outcome fields are only
// advanced by the adapter's publication seam or by read-only reconciliation.
type fleetPublicationIntent struct {
	Run               RunBinding               `json:"run"`
	Descriptor        FleetGitDescriptor       `json:"descriptor"`
	EndpointDigest    string                   `json:"endpoint_digest"`
	HeadOID           string                   `json:"head_oid"`
	BaseOID           string                   `json:"base_oid"`
	CreateReceipt     bool                     `json:"create_receipt,omitempty"`
	Declared          *FleetGitResultRef       `json:"declared_result,omitempty"`
	Failure           *fleetPublicationFailure `json:"failure,omitempty"`
	DrainProven       bool                     `json:"drain_proven,omitempty"`
	TerminalConfirmed bool                     `json:"terminal_confirmed,omitempty"`
}

func (i *fleetPublicationIntent) Equal(other *fleetPublicationIntent) bool {
	if i == nil || other == nil {
		return i == other
	}
	sameDeclared := i.Declared == nil && other.Declared == nil ||
		i.Declared != nil && other.Declared != nil && *i.Declared == *other.Declared
	sameFailure := i.Failure == nil && other.Failure == nil ||
		i.Failure != nil && other.Failure != nil && *i.Failure == *other.Failure
	return i.Run.Equal(other.Run) && i.Descriptor == other.Descriptor &&
		i.EndpointDigest == other.EndpointDigest && i.HeadOID == other.HeadOID && i.BaseOID == other.BaseOID &&
		i.CreateReceipt == other.CreateReceipt && sameDeclared && sameFailure &&
		i.DrainProven == other.DrainProven && i.TerminalConfirmed == other.TerminalConfirmed
}

func (i fleetPublicationIntent) result() FleetGitResultRef {
	return FleetGitResultRef{
		RepositoryID: i.Descriptor.RepositoryID, ResultEndpointID: i.Descriptor.ResultEndpointID,
		Ref: i.Descriptor.ResultRef, HeadOID: i.HeadOID, BaseOID: i.BaseOID,
	}
}

func (a *FleetGitAdapter) endpointDigest(d FleetGitDescriptor) string {
	return effectDigest([]string{a.config.Endpoints[d.SourceEndpointID], a.config.Endpoints[d.ResultEndpointID]})
}

func (r WorktreeRecord) validateFleetPublication() error {
	switch r.FleetRetentionReason {
	case "":
	case fleetTerminalUnconfirmed, fleetPublicationUnconfirmed, fleetDrainUnproven, fleetClearancePending:
		if r.Version < WorktreeRecordVersion {
			return errors.New("legacy record cannot carry fleet retention evidence")
		}
	default:
		return errors.New("invalid fleet retention reason")
	}
	i := r.FleetPublication
	if i == nil {
		return nil
	}
	lease, bound := r.LeaseReference()
	if r.Version < WorktreeRecordVersion || r.State != worktreeRecordReady || !bound ||
		i.Run.RunID != r.RunID || i.Run.Lease != lease || i.Descriptor.validateBinding(i.Run) != nil ||
		i.BaseOID != r.BaseCommit || i.Descriptor.BaseOID != i.BaseOID || !fleetGitOID(i.HeadOID) ||
		len(i.HeadOID) != len(i.BaseOID) || len(i.EndpointDigest) != 64 || !validResultObjectID(i.EndpointDigest) {
		return errors.New("invalid fleet publication intent")
	}
	if i.Declared != nil && (!i.CreateReceipt || *i.Declared != i.result()) {
		return errors.New("invalid fleet declared output")
	}
	if i.Failure != nil {
		if i.CreateReceipt || !i.Failure.valid() {
			return errors.New("invalid fleet publication failure")
		}
	}
	return nil
}

func (f fleetPublicationFailure) valid() bool {
	switch f.Code {
	case FleetGitResultRefRefused, FleetGitPushFailed:
		return f.Phase == "push"
	case FleetGitVerifyFailed:
		return f.Phase == "verify"
	case FleetGitTransferTimeout:
		return f.Phase == "push" || f.Phase == "verify"
	}
	return false
}

// editFleetPublication compares the prior intent while holding the allocation
// lock, so a second caller cannot take ownership of the publication transfer.
func editFleetPublication(ctx context.Context, ws *Workspace, lease LeaseRef, prior *fleetPublicationIntent, change func(*WorktreeRecord)) error {
	return updateEffectRecord(ctx, ctx, ws, lease, func(record *WorktreeRecord) error {
		if record.RecoveryCause != "" || !record.ExternalEffect.settled() {
			return errors.New("external effect evidence is unsettled")
		}
		if record.FleetRetentionReason == fleetTerminalUnconfirmed {
			return fleetTerminalUnconfirmed
		}
		if record.FleetPublication != nil && record.FleetPublication.TerminalConfirmed {
			return fleetClearancePending
		}
		// Retention may add drain evidence concurrently with a read-only
		// reconciliation. It does not change the selected publication.
		current := record.FleetPublication
		if current != nil && prior != nil {
			copy := *current
			copy.DrainProven = prior.DrainProven
			current = &copy
		}
		if !current.Equal(prior) {
			return errors.New("fleet publication intent changed")
		}
		change(record)
		return nil
	})
}

func fleetPublicationRecovery(ws *Workspace, err error) error {
	return &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: err}
}

func checkpointForFleetWorkspace(ws *Workspace) *GateCheckpoint {
	return &GateCheckpoint{
		TaskID: ws.TaskID, WorkspacePath: ws.RootDir,
		LeaseToken: ws.ManagedIdentity.Lease.Token, LeaseGeneration: ws.ManagedIdentity.Lease.Generation,
	}
}

func fleetRecordPath(ws *Workspace) string {
	return filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
}
