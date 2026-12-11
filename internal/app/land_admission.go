package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/storepaths"
)

// NewLandAdmissionPolicy connects the local completion reader to the pinned policy providers.
func NewLandAdmissionPolicy(client landqueue.AdmissionClient) landqueue.AdmissionPolicy {
	scope := client.Scope
	dbPath := filepath.Join(scope.Project, storepaths.DirName, storepaths.DaemonDBFileName)
	return landqueue.AdmissionPolicy{
		Resolver: landAdhocResolver{dbPath: dbPath, project: scope.Project}, Review: client.Review,
		CheckVerification: client.CheckVerification,
	}
}

type landAdhocResolver struct {
	dbPath  string
	project string
}

func (r landAdhocResolver) Engine(ctx context.Context, item landqueue.Item) (landqueue.EngineEvidence, error) {
	if item.Run == nil || item.Manual != nil {
		return landqueue.EngineEvidence{}, errors.New("this placement has no engine evidence resolver")
	}
	evidence, err := adhoclease.ReadLandResult(ctx, r.dbPath, r.project, item.Run.ID, item.Run.Attempt)
	if err != nil {
		return landqueue.EngineEvidence{}, fmt.Errorf("no usable ad hoc terminal finalizer record: %w", err)
	}
	author, err := runstate.New(r.dbPath).InspectLandingAuthor(ctx, r.project, evidence.Binding)
	if err != nil {
		return landqueue.EngineEvidence{}, fmt.Errorf("verify recorded stage attribution: %w", err)
	}
	if evidence.Actor != "" && author != "" && evidence.Actor != author {
		return landqueue.EngineEvidence{}, errors.New("recorded stage author differs from the terminal finalizer actor")
	}
	ref := evidence.Ref
	if err := executor.ValidateWorkspaceResultRef(ctx, &ref); err != nil {
		return landqueue.EngineEvidence{}, fmt.Errorf("retained ref %q does not prove recorded head %s: %w", ref.Branch, ref.HeadCommit, err)
	}
	source := wire.GitLandSource{
		Repository: ref.RepositoryCommonDir,
		Ref:        ref.Branch,
		BaseOID:    ref.BaseCommit,
		HeadOID:    ref.HeadCommit,
	}
	if item.Source != (wire.GitLandSource{}) && item.Source != source {
		return landqueue.EngineEvidence{}, errors.New("submitted source differs from the finalizer's retained delivery")
	}
	return landqueue.EngineEvidence{
		Reference:   evidence.OperationID,
		Source:      source,
		GateResults: evidence.GateResults,
		Run: wire.LandRunEvidence{
			RunID: evidence.RunID, Attempt: evidence.Attempt,
			ReceiptRef: evidence.OperationID, OwnerScope: evidence.OwnerScope, Actor: evidence.Actor,
		},
	}, nil
}
