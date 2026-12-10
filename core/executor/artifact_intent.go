package executor

import (
	"encoding/json"
	"errors"
	"strings"
)

// ArtifactIntentPrefix marks an in-flight visit's journaled artifact request.
// The intent is recovery evidence for an uncertain send, never stage output:
// its visit stays in flight until complete_visit records the acknowledgment.
const ArtifactIntentPrefix = "artifact-intent:"

// ArtifactIntent encodes the exact sealed request journaled before a send.
func ArtifactIntent(r ArtifactRequest) (RunStateArtifact, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return RunStateArtifact{}, err
	}
	return RunStateArtifact{Reference: ArtifactIntentPrefix + r.Phase + ":" + r.OperationKey, Digest: r.InputDigest, Content: string(raw)}, nil
}

// ParseArtifactIntent returns the journaled request after checking that its
// reference and digest are the request's own sealed identity.
func ParseArtifactIntent(a RunStateArtifact) (ArtifactRequest, error) {
	var r ArtifactRequest
	invalid := errors.New("invalid artifact intent")
	if !strings.HasPrefix(a.Reference, ArtifactIntentPrefix) || json.Unmarshal([]byte(a.Content), &r) != nil {
		return r, invalid
	}
	sealed := r
	SealArtifactRequest(&sealed)
	if (r.Phase != "prepare" && r.Phase != "publish") || sealed.InputDigest != r.InputDigest || sealed.OperationKey != r.OperationKey || a.Digest != r.InputDigest || a.Reference != ArtifactIntentPrefix+r.Phase+":"+r.OperationKey {
		return r, invalid
	}
	return r, nil
}
