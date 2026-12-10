// Package model — review-result types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type ReviewResult = internalmodel.ReviewResult
type CreateReviewResult = internalmodel.CreateReviewResult

const (
	ReviewTypeDesign = internalmodel.ReviewTypeDesign
	ReviewTypeCode   = internalmodel.ReviewTypeCode
	ReviewTypePlan   = internalmodel.ReviewTypePlan

	ReviewVerdictApproved                     = internalmodel.ReviewVerdictApproved
	ReviewVerdictNeedsRevision                = internalmodel.ReviewVerdictNeedsRevision
	ReviewVerdictEscalate                     = internalmodel.ReviewVerdictEscalate
	ReviewVerdictRejected                     = internalmodel.ReviewVerdictRejected
	ReviewVerdictStructuralPreconditionPassed = internalmodel.ReviewVerdictStructuralPreconditionPassed
	ReviewVerdictUnableToEvaluate             = internalmodel.ReviewVerdictUnableToEvaluate
)
