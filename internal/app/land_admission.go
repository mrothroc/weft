package app

import (
	"context"
	"errors"
	"path/filepath"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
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

// ReviewStopLoader checks the immutable inbox entry against the frozen dispatch selection.
type ReviewStopLoader func(context.Context, landqueue.Item) (ingress.Candidate, error)
type landAdhocResolver struct {
	stop    ReviewStopLoader
	dbPath  string
	project string
}

func (r landAdhocResolver) Engine(ctx context.Context, item landqueue.Item) (landqueue.EngineEvidence, error) {
	if item.Run == nil || item.Manual != nil {
		return landqueue.EngineEvidence{}, errors.New("this placement has no engine evidence resolver")
	}
	var stop *wire.LandReviewStop
	var evidence adhoclease.LandResultEvidence
	var source wire.GitLandSource
	var err error
	if r.stop != nil {
		c, loadErr := r.stop(ctx, item)
		if loadErr != nil {
			return landqueue.EngineEvidence{}, loadErr
		}
		if c.Project != r.project || c.SourceRoot != r.project || c.RunID != item.Run.ID || c.Attempt != item.Run.Attempt || c.Source != item.Source {
			return landqueue.EngineEvidence{}, ingress.ErrRefused
		}
		evidence, err = ingress.ResolveReviewStop(ctx, r.dbPath, c)
		source = c.Source
		stop = &wire.LandReviewStop{Reason: c.Reason, Gate: evidence.ReviewGate, EventDigest: c.Digest}
	} else {
		evidence, source, err = ingress.ResolveCompletion(ctx, r.dbPath, r.project, item.Run.ID, item.Run.Attempt)
	}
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
			Stop: stop, RunID: evidence.RunID, Attempt: evidence.Attempt,
			ReceiptRef: evidence.OperationID, OwnerScope: evidence.OwnerScope, Actor: evidence.Actor,
		},
	}, nil
}
