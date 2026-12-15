package app

import (
	"context"
	"errors"
	"path/filepath"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/landqueue/ingress"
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
	evidence, source, err := ingress.ResolveCompletion(ctx, r.dbPath, r.project, item.Run.ID, item.Run.Attempt)
	if err != nil {
		return landqueue.EngineEvidence{}, err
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
