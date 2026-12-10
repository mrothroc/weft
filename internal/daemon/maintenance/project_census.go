package maintenance

import (
	"context"
	"os"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"
	"wefthq.dev/weft/internal/procidentity"
)

// ProjectLaunch is retained native owner/observed-launch evidence, not request
// data. SourceIdentity is the physical inventoried source, never cwd or a runtime
// index. A caller must obtain these records through their existing storage owner.
// Names/argv only add the KB 8f5ba284 refusal; they never grant identity or
// foreignness. Expiry and a caller's foreign flag are not evidence.
type ProjectLaunch struct {
	SourceIdentity, Role, Executable string
	Host                             public.ProcessHostIdentity
	Evidence                         execproc.ProcessEvidence
	Facts                            execproc.ProcessFinishFacts
}

// ExecutableIdentities is implemented by the existing executable/cache owner.
// It is native composition evidence and cannot be supplied through the protocol.
type ExecutableIdentities interface {
	Matches(context.Context, string) (bool, error)
}

// ProjectCensusRequest binds native owner history and a read-only executable
// inventory. Neither a caller-selected name nor an argv prefix grants identity.
type ProjectCensusRequest struct {
	Executables    ExecutableIdentities
	SourceIdentity string
	ProjectRoot    string
	Coordinator    procidentity.NativeProcess
	Host           public.ProcessHostIdentity
	Launches       []ProjectLaunch
}

func censusRequest(r ProjectCensusRequest) projectcensus.ProjectCensusRequest {
	return projectcensus.Adapt(projectcensus.RequestFields[ExecutableIdentities, ProjectLaunch](r))
}

// The reviewed source inventory covers this facade. Its binding test checks
// the digest of the classifier at the new, nested location.
const projectCensusImplementationDigest = "074eafdab656c8e17f91002eb1a05c48171f49b5337587a064c6357ab5c97211"

// CheckProjectQuiescence inspects a fresh unscoped native table. It is a denial
// prerequisite, not effect authority, a drain receipt or a reusable clear flag.
// Unreadable same-user rows obstruct. Readable unbound rows use owner-held
// binary identities and verified ancestry; no runtime journal discovery occurs.
func CheckProjectQuiescence(ctx context.Context, r ProjectCensusRequest) error {
	if r.Coordinator.Process.PID != os.Getpid() || r.Executables == nil {
		return projectcensus.Unproven()
	}
	return projectcensus.CheckWithCapture(ctx, censusRequest(r), procidentity.CaptureIndependentTable)
}
