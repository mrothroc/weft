package daemonproto

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
)

const StageRecoveryCapability = "daemon:adhoc-stage-recovery-v1"

// StageCrash binds an exit to an independent visit without exporting native session material.
type StageCrash struct {
	PublicationKey string `json:"publication_key"`
	Stage          string `json:"stage"`
	Anchor         string `json:"anchor"`
	Engine         string `json:"engine"`
	SessionHash    string `json:"session_hash"`
	DescriptorHash string `json:"descriptor_hash"`
	Visit          uint64 `json:"visit"`
	Revision       uint64 `json:"revision"`
}

// CrashEvidence is derived again under the grant fence before signing. Only
// a typed engine exit with a completed anchor in this acquisition qualifies.
func CrashEvidence(s executor.RunState) *StageCrash {
	if len(s.StageVisits) == 0 {
		return nil
	}
	v := s.StageVisits[len(s.StageVisits)-1]
	a, ok := s.AffinitySessions[v.IndependentOf]
	if !ok || v.IndependentOf == "" || a.SessionID == "" || a.Principal != s.Context.AuthorRef || v.Termination == nil || v.Termination.Kind != executor.TerminalReportFail {
		return nil
	}
	if v.Termination.EngineExit != executor.EscalationReasonEngineCrash || v.Status != "aborted" || v.Number != uint64(len(s.StageVisits)) || v.ActorRef == "" || v.ActorRef == s.Context.AuthorRef {
		return nil
	}
	for i := len(s.StageVisits) - 2; i >= 0; i-- {
		source := s.StageVisits[i]
		if source.Stage != v.IndependentOf {
			continue
		}
		var output struct{ Data executor.ArtifactStageOutput }
		if source.Status != "complete" || source.ActorRef != a.Principal || source.Session != a || source.GrantFingerprint != v.GrantFingerprint ||
			json.Unmarshal([]byte(source.Output.Content), &output) != nil {
			return nil
		}
		ack := output.Data.Receipt
		if ack.Binding.RunID != s.RunID || ack.Binding.Visit != source.Number || ack.Binding.Stage != source.Stage || ack.OperationKey == "" || ack.Phase != "publish" {
			return nil
		}
		return &StageCrash{
			PublicationKey: ack.OperationKey, Stage: v.Stage, Anchor: v.IndependentOf,
			Visit: v.Number, Revision: s.Revision, Engine: a.Engine,
			SessionHash:    fmt.Sprintf("%x", sha256.Sum256([]byte(a.SessionID))),
			DescriptorHash: executor.ArtifactDigest(a),
		}
	}
	return nil
}

func (c StageCrash) valid() bool {
	return adhocID(c.PublicationKey) && adhocID(c.Stage) && adhocID(c.Anchor) && c.Stage != c.Anchor && adhocID(c.Engine) && c.Visit > 1 && c.Revision > 0 && ValidLifecycleDigest(c.SessionHash) && ValidLifecycleDigest(c.DescriptorHash)
}

// StageRecovery identifies one settled predecessor and the exact publication
// the independent visit consumed. The provider repeats the lookup at reserve.
type StageRecovery struct {
	DefinitionDigest string               `json:"definition_digest"`
	FailureID        string               `json:"failure_id"`
	Scope            AdhocEffectScope     `json:"scope"`
	Updated          time.Time            `json:"updated"`
	Crash            StageCrash           `json:"crash"`
	Publication      executor.ArtifactAck `json:"publication"`
}

// Recovery is exclusive with all other claim routes. Empty extensions preserve
// the original command and its digest for peers without this capability.
func (c TaskAdhocCommand) validStageRecovery(op AdhocEffectOperation) bool {
	if c.Crash == nil && c.RecoverFailure == "" {
		return c.RecoveryDigest == ""
	}
	if op.Run.Placement != "adhoc" || c.Reconcile != nil || c.Fix != nil || c.RangePrecondition != nil ||
		c.Artifact != nil || c.Gate != nil || c.Event != nil || c.Result != nil || c.From != "" || c.State != "" || c.Percentage != 0 {
		return false
	}
	if c.Crash != nil {
		return op.Kind == "fail" && c.Crash.valid() && c.ClaimPolicy == nil && c.ExpectedUpdatedAt == nil &&
			c.RecoverFailure == "" && c.RecoveryDigest == "" && c.Message != ""
	}
	return op.Kind == "reserve" && adhocID(c.RecoverFailure) && ValidLifecycleDigest(c.RecoveryDigest) &&
		c.ExpectedUpdatedAt != nil && !c.ExpectedUpdatedAt.IsZero() && c.ClaimPolicy != nil && c.ClaimPolicy.Handoff == nil &&
		op.Run.PredecessorRunID != "" && op.Run.PredecessorRunID != op.Run.RunID && c.Message == ""
}
