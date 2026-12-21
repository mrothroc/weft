package landqueue

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

// EngineEvidence is one item's resolved terminal engine evidence: the run
// identity, the finalizer (or manual session) record that proves a successful
// delivery, and the admitted source tuple. Reference is opaque to the queue;
// it is recorded in the journal and the admission receipt.
type EngineEvidence struct {
	// Reference is the resolvable finalizer record, or a manual engine
	// session reference. An empty reference is not evidence.
	Reference string
	// Source is the admitted source interval from the terminal delivery.
	Source wire.GitLandSource
	// Run is the identity recorded by the receipt owner.
	Run wire.LandRunEvidence
	// GateResults belongs to the same confirmed terminal receipt as Source.
	GateResults []gate.GateResult
}

// EvidenceResolver resolves each item's admission evidence from its owning
// placement. A nil resolver, or an error, means the evidence cannot be
// resolved and admission must fail closed. The pool and manual placements are
// resolved by their own owners; an unimplemented placement returns an error
// rather than admitting.
type EvidenceResolver interface {
	Engine(ctx context.Context, item Item) (EngineEvidence, error)
}

// AdmissionPolicy is the queue's Ports.Admit implementation. It refuses an
// item whose engine or review evidence cannot be resolved and names the item,
// the missing evidence and the next step for the operator.
type AdmissionPolicy struct {
	Resolver          EvidenceResolver
	Review            func(context.Context, Item, EngineEvidence) (wire.LandAdmitResponse, error)
	CheckVerification func(context.Context, Item, EngineEvidence, string) (string, *Failure)
}

// Admit resolves and checks one item's evidence. It never admits on a
// placement whose evidence cannot be resolved.
func (p AdmissionPolicy) Admit(ctx context.Context, item Item) (Admission, *Failure) {
	return p.AdmitAtTarget(ctx, item, "")
}

// AdmitAtTarget checks the receipt against the OID the queue will prepare on.
func (p AdmissionPolicy) AdmitAtTarget(ctx context.Context, item Item, targetOID string) (Admission, *Failure) {
	if p.Resolver == nil {
		return Admission{}, refusal(MissingEngineEvidence, item,
			"no engine evidence owner resolves this placement",
			"configure an admission owner for the item's placement")
	}
	engine, err := p.Resolver.Engine(ctx, item)
	if err != nil || strings.TrimSpace(engine.Reference) == "" || engine.Source == (wire.GitLandSource{}) {
		detail := "engine evidence: no resolvable run identity and finalizer record"
		if err != nil {
			detail = fmt.Sprintf("engine evidence: %v", err)
		}
		return Admission{}, refusal(MissingEngineEvidence, item, detail,
			"submit a settled ad hoc run with a confirmed terminal finalizer record and its retained branch")
	}
	if p.Review == nil {
		return Admission{}, refusal(MissingReviewVerdict, item,
			"review evidence: no admission policy owner resolves this item",
			"configure a policy owner and record an applicable APPROVED review for the result head")
	}
	review, err := p.Review(ctx, item, engine)
	if err != nil {
		return Admission{}, refusal(MissingReviewVerdict, item,
			fmt.Sprintf("review evidence: %v", err),
			"record an applicable APPROVED review for the result head")
	}
	switch review.Disposition {
	case wire.LandAdmitted:
		if p.CheckVerification != nil {
			verified, f := p.CheckVerification(ctx, item, engine, targetOID)
			if f != nil {
				return Admission{}, f
			}
			targetOID = verified
		}
		return Admission{
			Acceptance: review.Acceptance, Source: engine.Source, Reference: engine.Reference, Subject: review.OwnerSubject,
			PolicyReference: review.AdmissionRef, ReviewReference: review.ReviewEvidenceRef,
			OwnerInput:            item.OwnerInput,
			VerificationTargetOID: targetOID,
		}, nil
	case wire.LandReviewNotApproved:
		return Admission{}, refusal(ReviewNotApproved, item, review.Detail, review.NextStep)
	case wire.LandMissingReviewVerdict:
		return Admission{}, refusal(MissingReviewVerdict, item, review.Detail, review.NextStep)
	default:
		return Admission{}, refusal(MissingReviewVerdict, item,
			"review evidence: no applicable admission decision",
			"record an applicable APPROVED review for the result head")
	}
}

func refusal(reason Reason, item Item, detail, next string) *Failure {
	return fail(Refused, reason, fmt.Sprintf("item %q: %s", item.Key, detail), next)
}
