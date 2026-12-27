package daemonproto

import (
	"encoding/json"
	"slices"

	"wefthq.dev/weft/core/executor"
)

const MethodArtifactHookContract = "artifact_hook_contract"
const ArtifactEscalationExtension = "adhoc-artifact-escalation-v1"
const ArtifactEscalationVersion = 1

func (c ArtifactHookContract) SupportsArtifactEscalation() bool {
	return slices.Contains(c.Extensions, ArtifactEscalationExtension)
}

const ArtifactFindingsExtension = "artifact-findings-v1"
const ArtifactFindingIdentityExtension = "artifact-finding-identity-v1"
const ArtifactFindingIdentityCapability = "execution:" + ArtifactFindingIdentityExtension
const ArtifactFeedbackIdentityVersion = 2

// ArtifactFeedbackVersion selects the newest feedback form accepted by the serving peer.
func (c ArtifactHookContract) ArtifactFeedbackVersion() int {
	if slices.Contains(c.Extensions, ArtifactFindingIdentityExtension) {
		return ArtifactFeedbackIdentityVersion
	}
	if slices.Contains(c.Extensions, ArtifactFindingsExtension) {
		return 1
	}
	return 0
}

// ValidateArtifactFeedback checks the wire shape negotiated for this request.
func ValidateArtifactFeedback(version int, ack executor.ArtifactAck) error {
	if (version == 0 && ack.Findings != nil) ||
		(version > 0 && ack.Review == "revision_required" && len(ack.Findings) == 0) {
		return executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	if version < ArtifactFeedbackIdentityVersion {
		for _, finding := range ack.Findings {
			if finding.RuleID != "" || finding.TargetAnchor != "" {
				return executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
			}
		}
	}
	return nil
}

const ArtifactStageActorsExtension = "stage-actors-v1"
const ArtifactInputsExtension = "artifact-inputs-v1"
const ArtifactRevisionRoutingExtension = "revision-routing-v1"

const ArtifactHookCapability = "execution:artifact-hooks-v1"

// ArtifactDistinctActorExtensions returns the extensions a provider must
// advertise when the attesting actor differs from the author: stage actors, the
// earlier artifact inputs they read, and revision routing for the result. It is
// the single declaration the host check, weft-local's advertisement and the
// shared conformance case all consume; a fresh slice is returned so callers
// never share mutable state.
func ArtifactDistinctActorExtensions() []string {
	return []string{ArtifactStageActorsExtension, ArtifactInputsExtension, ArtifactRevisionRoutingExtension}
}

// MissingDistinctActorExtensions reports, in declaration order, the extensions
// from ArtifactDistinctActorExtensions that c does not advertise. An empty
// result means c can attest an actor distinct from the author; the host check
// and the shared conformance case both consume this predicate.
func MissingDistinctActorExtensions(c ArtifactHookContract) []string {
	var missing []string
	for _, extension := range ArtifactDistinctActorExtensions() {
		if !slices.Contains(c.Extensions, extension) {
			missing = append(missing, extension)
		}
	}
	return missing
}

type ArtifactHookContract struct {
	Extensions []string `json:"extensions,omitempty"`
	Version    int      `json:"version"`
	Supported  bool     `json:"supported"`
	Handlers   []string `json:"handlers"`
}

func DecodeArtifactHookContract(raw json.RawMessage) (ArtifactHookContract, error) {
	var c ArtifactHookContract
	if err := DecodeClosed(raw, &c); err != nil {
		return c, err
	}
	if c.Version != 1 || !c.Supported || len(c.Handlers) == 0 {
		return c, executor.ArtifactFailure("ARTIFACT_HOOK_VERSION_UNSUPPORTED", nil)
	}
	return c, nil
}
func DecodeArtifactRequest(raw json.RawMessage) (executor.ArtifactRequest, error) {
	var r executor.ArtifactRequest
	if len(raw) > executor.MaxArtifactWireBytes {
		return r, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	if err := DecodeClosed(raw, &r); err != nil {
		return r, err
	}
	sealed := r
	executor.SealArtifactRequest(&sealed)
	if r.Version != 1 || r.Hook.Version != 1 || r.Hook.Handler == "" || r.Binding.Actor == "" || r.Binding.TaskRef == "" || r.Binding.RunID == "" || r.Binding.Attempt == 0 || r.Binding.Generation == "" || r.Binding.Visit == 0 || r.Binding.Stage == "" || r.Binding.WorkflowDigest == "" || r.InputDigest != sealed.InputDigest || r.OperationKey != sealed.OperationKey {
		return r, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	switch r.Phase {
	case "prepare", "publish", "read":
		return r, nil
	}
	return r, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
}
