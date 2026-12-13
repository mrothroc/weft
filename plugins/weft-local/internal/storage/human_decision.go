package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type HumanDecisionFilter struct {
	Subject, TaskID string
	ProjectIDs      []string
	State           string
	Limit, Offset   int
}

// HumanDecisionTx is available only inside the provider transaction. A
// settlement compares the original revision and pending state before writing.
type HumanDecisionTx interface {
	CreateHumanDecision(context.Context, *model.HumanDecisionRequest) error
	GetHumanDecision(context.Context, string) (*model.HumanDecisionRequest, error)
	ListHumanDecisions(context.Context, HumanDecisionFilter) ([]model.HumanDecisionRequest, error)
	SettleHumanDecision(context.Context, *model.HumanDecisionRequest) error
}

// Source namespaces separate producer pauses from unbound history.
func RunRequestID(kind, id string) string {
	raw, _ := json.Marshal([2]string{kind, id})
	return fmt.Sprintf("r.%x", sha256.Sum256(raw))
}
func DecisionFingerprint(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

type RunBinding struct {
	Root, Source, Task, Project, RunID, Parked, Fingerprint, Escalation, Prepared, Resolved string
	Intent                                                                                  *PendingEscalation
	Receipt                                                                                 *model.HumanDecisionRequest
}
type RunDecisionTx interface {
	HasPreparedRun(context.Context, string) (bool, error)
	RunDatabase(context.Context) (string, error)
	RunBinding(context.Context, string) (*RunBinding, error)
	GuardRun(context.Context, string, string) error
	PrepareRun(context.Context, *model.HumanDecisionRequest, RunBinding) error
	ReleaseRun(context.Context, string, string) error
	SettleRun(context.Context, *model.HumanDecisionRequest, string) error
	BindResolution(context.Context, string, string) error
	NativeRun(context.Context, string, *escalation.Escalation) (*escalation.Escalation, error)
}
