package reviewadapter

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	codereviewwire "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire"
)

// CodeGateArtifact returns the plugin-owned artifact shape expected by the
// local/cloud code-review gate router.
func CodeGateArtifact(in CodeInput) any {
	return in.codeGateInput()
}

// CodeReviewRouteArtifact returns the plugin-owned provider route artifact.
// CodeFile and codereviewwire.File are both aliases of the canonical
// sourcefile.File, so the file slice passes through without conversion.
func CodeReviewRouteArtifact(in CodeInput) (any, error) {
	return codereviewwire.NewArtifact(in.Files, in.Root, in.Guidance, in.ProjectID, in.ReleaseID)
}

// ExpectedCodeReviewSourceSHA computes the digest for the provider route
// artifact produced from the same input. See CodeReviewRouteArtifact for the
// alias-identity pass-through rationale.
func ExpectedCodeReviewSourceSHA(in CodeInput) (string, error) {
	return codereviewwire.ExpectedSHA(in.Files, in.Root, in.Guidance, in.ProjectID, in.ReleaseID)
}

// RunLocalCodeReview runs the deterministic local code-review pipeline and
// returns its neutral host envelope.
func RunLocalCodeReview(ctx context.Context, input CodeInput) (*coreresult.Result, error) {
	pipeline := pluginreview.NewPipeline[codegate.CodeInput](
		"local",
		codegate.CodeDimensions,
		codegate.DefaultThreshold,
		codegate.NewStaticGate(),
	)
	result, err := pipeline.Run(ctx, input.codeGateInput())
	if err != nil {
		return nil, err
	}
	return reviewResultToCore(result, "local-code-review")
}
