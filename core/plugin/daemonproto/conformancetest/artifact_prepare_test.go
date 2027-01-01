package conformancetest

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type publishOnlyConflict struct{ phases []string }

func (*publishOnlyConflict) Contract(context.Context) error { return nil }
func (p *publishOnlyConflict) Invoke(_ context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	p.phases = append(p.phases, r.Phase)
	if r.Phase == "publish" {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_REVISION_CONFLICT", errors.New("held by incumbent, wait for release"))
	}
	return executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest}, nil
}

func TestArtifactPrepareConflictConformance(t *testing.T) {
	p := new(publishOnlyConflict)
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare"}
	executor.SealArtifactRequest(&r)
	if err := checkPrepareConflict(t.Context(), p, r, "incumbent", "release"); err == nil || len(p.phases) != 1 || p.phases[0] != "prepare" {
		t.Fatalf("publish-only provider: phases=%v result=%v", p.phases, err)
	}
}
