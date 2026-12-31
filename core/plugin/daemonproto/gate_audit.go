package daemonproto

import (
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin"
)

const CapabilityGateEvaluationV2 = "daemon:gate-evaluation-v2"

// GateAuditProfile is captured with the daemon binding. Its zero value
// represents a strict peer that understands only the original audit.
type GateAuditProfile struct{ version2 bool }

// GateAuditFor selects the profile advertised by the bound provider.
func GateAuditFor(capabilities []plugin.CapabilityDecl) GateAuditProfile {
	for _, c := range capabilities {
		if c.Name == CapabilityGateEvaluationV2 {
			return GateAuditProfile{version2: true}
		}
	}
	return GateAuditProfile{}
}

// Project selects the peer representation before forming a durable command.
// Never change a frozen command or silently discard recorded effort.
func (p GateAuditProfile) Project(record executor.GateEvaluationRecord) (executor.GateEvaluationRecord, error) {
	if !p.version2 {
		if record.Effort != "" {
			return executor.GateEvaluationRecord{}, errors.New("gate evaluation audit requires provider upgrade to " + CapabilityGateEvaluationV2)
		}
		if record.SchemaVersion == executor.GateEvaluationSchemaVersion {
			record.SchemaVersion = 1
		}
	}
	return record, nil
}
