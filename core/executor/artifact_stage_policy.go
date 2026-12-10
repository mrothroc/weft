package executor

import (
	"context"
	"wefthq.dev/weft/core/process"
)

// ArtifactInput pins the original publication, independently of its replacement.
type ArtifactInput struct {
	Binding   ArtifactBinding      `json:"binding"`
	Hook      process.ArtifactHook `json:"hook"`
	StoredRef string               `json:"stored_ref"`
	Revision  string               `json:"revision"`
	Receipt   string               `json:"receipt"`
}
type ArtifactStagePlan struct {
	Mode    string
	Inputs  []ArtifactInput
	Files   []ArtifactFile
	Receipt ArtifactAck
}

// ArtifactStagePlanner is optional; policy and capability names remain opaque.
type ArtifactStagePlanner interface {
	PlanArtifactStage(context.Context, process.State, ArtifactBinding, RunState) (ArtifactStagePlan, error)
}

func ArtifactDeclarationDigest(s process.State) string {
	return ArtifactDigest(struct {
		Outputs []process.OutputArtifact
		Hook    *process.ArtifactHook
	}{s.Outputs, s.ArtifactHook})
}
