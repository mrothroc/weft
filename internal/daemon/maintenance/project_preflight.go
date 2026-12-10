package maintenance

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// ProjectQuiescencePrecondition installs a host-local fresh native inspection
// in the public owner preflight. It is not a wire classifier or a provider lease
// storage reader. Owner history must come from the existing native adapters.
func ProjectQuiescencePrecondition(ctx context.Context, r ProjectCensusRequest) func(string, public.MaintenanceRequest) error {
	return func(method string, p public.MaintenanceRequest) error {
		bound := false
		for _, source := range p.Sources {
			if source.Identity == r.SourceIdentity {
				bound = true
			}
		}
		if !bound {
			return public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", method, p.OperationID, p.Session.SessionID)
		}
		if err := CheckProjectQuiescence(ctx, r); err != nil {
			return projectCarryCensusCause(projectRebindCensusRefusal(method, p, err), err)
		}
		return nil
	}
}

func projectRebindCensusRefusal(method string, p public.MaintenanceRequest, err error) *transport.ProtocolError {
	refused := public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", method, p.OperationID, p.Session.SessionID)
	var census *transport.ProtocolError
	if !errors.As(err, &census) || census.Code != "CONFLICT" || census.ErrorKind() != "maintenance_quiescence_unproven" {
		return refused
	}
	suffix, ok := strings.CutPrefix(census.Message, "maintenance_quiescence_unproven pid=")
	pid, parseErr := strconv.Atoi(suffix)
	if ok && parseErr == nil && pid > 0 && strconv.Itoa(pid) == suffix {
		refused.Message = census.Message
	}
	return refused
}

func projectCarryCensusCause(refused *transport.ProtocolError, original error) error {
	var cause *os.PathError
	if errors.As(original, &cause) && strings.HasPrefix(cause.Op, "census/") {
		return projectcensus.AttachRefusal(refused, cause)
	}
	return refused
}
