// Package result defines the domain-neutral outcome envelope shared by gate
// runners, command routing, review conversion, and review side-effect paths.
//
// This package is the canonical home for the neutral Result and
// Violation types first introduced by an earlier neutrality contract. The
// envelope deliberately carries only generic orchestration fields; producer
// packages put rich review, scoring, audit, and policy data in Result.Details
// as opaque JSON.
//
// The package coexists with several older or richer result shapes:
//   - weft-local internal review.ReviewResult remains the rich plugin DTO
//     serialized into Result.Details.
//   - internal gate Result and the old gate package GateResult / Violation
//     types were retired during an earlier cleanup.
//   - gate/result.Result is a temporary type-alias shim for callers that have
//     not yet moved to this package.
//
// New work should import this package directly. That includes
// CLI review formatting, design-review side effects, GateService, and
// review-result conversion.
package result
