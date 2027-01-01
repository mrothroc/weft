package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
	iexecutor "wefthq.dev/weft/internal/executor"
)

const MaxFixFeedback = 64 << 10

func fixError(code string) error { return RefuseInput(code, errors.New(code)) }

// ValidateFix validates paired local inputs before any placement can act.
func (in *DispatchInput) ValidateFix() error {
	if in.FixBase == "" && in.FixFeedback == "" {
		return nil
	}
	if strings.HasPrefix(in.FixBase, "weft/lease/") {
		in.FixBase = "refs/heads/" + in.FixBase
	}
	if !daemonproto.ValidFixBranch(in.FixBase) || in.Placement != "adhoc" || in.TaskID == "" ||
		in.Prompt != "" || in.StageRange != nil || in.Force || in.Target != "" || in.TargetRoot != "" ||
		in.ProviderOptions != nil || in.ImageSelection != "" || in.ProjectID != "" || in.SchedulerOrigin != nil {
		return fixError("FIX_INPUT_INVALID")
	}
	s := in.FixFeedback
	if len(s) > MaxFixFeedback || !utf8.ValidString(s) || strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
		return fixError("FIX_FEEDBACK_INVALID")
	}
	return nil
}

type fixPlan struct {
	Attempt    uint64
	Condition  daemonproto.FixPrecondition
	Result     executor.WorkspaceResultRef
	SourceHead string
}

func (p *PreparedDispatch) prepareFix(ctx context.Context, contract daemonproto.AdhocContractResult, quest *iexecutor.Quest) error {
	a := p.service.deps.Adhoc
	if !a.FixRounds || !a.ClaimReporting || p.workflow == nil || a.Provisioner != nil || a.ExecutionSettingsVersion != executor.ExecutionSettingsVersion {
		return fixError("FIX_PROVIDER_UNSUPPORTED")
	}
	def, err := p.workflow.EffectiveDefinition()
	if err != nil {
		return err
	}
	fp, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil {
		return err
	}
	q := daemonproto.FixQuery{Version: 1, Attachment: contract.AdhocAttachmentScope, Task: p.input.TaskID, Branch: p.input.FixBase, Process: def.Name, Fingerprint: fp}
	req, err := json.Marshal(q)
	if err != nil {
		return err
	}
	raw, err := a.TaskCall(ctx, daemonproto.MethodTaskAdhocFixPosition, req)
	if err != nil {
		var pe *transport.ProtocolError
		var restart interface{ DaemonRestartRequired() bool }
		if errors.As(err, &restart) && restart.DaemonRestartRequired() {
			return err
		}
		if errors.As(err, &pe) {
			if pe.ErrorKind() == "fix_position_changed" {
				return fixError("FIX_POSITION_CHANGED")
			}
			if pe.ErrorKind() == "fix_base_not_task_result" {
				return fixError("FIX_BASE_NOT_TASK_RESULT")
			}
			if pe.Code == "METHOD_NOT_FOUND" || pe.Code == "UNKNOWN_METHOD" || pe.ErrorKind() == daemonproto.ErrorKindMethodNotFound {
				return fixError("FIX_PROVIDER_UNSUPPORTED")
			}
		}
		return err
	}
	pos, err := daemonproto.DecodeFixPosition(raw, q)
	if err != nil {
		return fixError("FIX_PROVIDER_UNSUPPORTED")
	}
	stage, ok := def.States[pos.Stage]
	entry, exists := def.States[pos.Entry]
	if !exists || entry.Terminal || !ok || stage.Terminal || stage.ExecutorAction != pos.Action || quest.Revision != nil {
		return fixError("FIX_POSITION_CHANGED")
	}
	if len(quest.ResumeDecisions) != 0 || stage.Execution != nil && (stage.Execution.SessionAffinity != "" || stage.Execution.IndependentOf != "") {
		return fixError("FIX_RESUME_UNSUPPORTED")
	}
	var pin executor.StageInput
	if v, exists := quest.Context.Extra[executor.StageInputKey]; exists {
		b, e := json.Marshal(v)
		if e != nil || json.Unmarshal(b, &pin) != nil || pin.Stage != pos.Stage || pin.Action != pos.Action {
			return fixError("FIX_POSITION_CHANGED")
		}
	}
	if pin.StoredRef != pos.StoredRef || pin.Revision != pos.Revision {
		return fixError("FIX_POSITION_CHANGED")
	}
	p.workflow.StartState = pos.Entry
	p.fix = &fixPlan{Condition: daemonproto.FixPrecondition{Position: pos, Feedback: fmt.Sprintf("%x", sha256.Sum256([]byte(p.input.FixFeedback)))}}
	return p.checkFix(ctx)
}

func (p *PreparedDispatch) checkFix(ctx context.Context) error {
	f := p.fix
	if f == nil {
		return nil
	}
	pos := f.Condition.Position
	db := filepath.Join(p.storeRoot, ".weft", "daemon.db")
	ev, err := adhoclease.ReadCompletedResult(ctx, db, p.input.Root, pos.RunID)
	if err != nil {
		return fixError("FIX_BASE_UNVERIFIABLE")
	}
	if ev.OwnerScope == nil || *ev.OwnerScope != pos.Scope || ev.Ref.Branch != pos.Query.Branch || ev.Ref.HeadCommit != pos.Head || ev.Ref.BaseCommit != pos.Base {
		return fixError("FIX_BASE_NOT_TASK_RESULT")
	}
	if found, e := runstate.New(db).HasRangeHandoff(ctx, pos.RunID); e != nil || found {
		return fixError("FIX_BASE_UNVERIFIABLE")
	}
	if f.Condition.Operation != "" && (ev.OperationID != f.Condition.Operation || ev.Attempt != f.Attempt || ev.Ref != f.Result) {
		return fixError("FIX_BASE_CHANGED")
	}
	head, err := executor.ValidateUnmergedStart(ctx, p.input.Root, ev.Ref, f.SourceHead)
	switch {
	case errors.Is(err, executor.ErrStartMissing):
		return fixError("FIX_BASE_MISSING")
	case errors.Is(err, executor.ErrStartMerged):
		return fixError("FIX_BASE_MERGED")
	case errors.Is(err, executor.ErrStartChanged):
		return fixError("FIX_BASE_CHANGED")
	case err != nil:
		return fixError("FIX_BASE_UNVERIFIABLE")
	}
	f.Result, f.SourceHead, f.Condition.Operation, f.Attempt = ev.Ref, head, ev.OperationID, ev.Attempt
	return nil
}

func (p *PreparedDispatch) initialWork() worker.InitialWork {
	pos := p.fix.Condition.Position
	return worker.InitialWork{Stage: pos.Stage, StoredRef: pos.StoredRef, Revision: pos.Revision, Augment: func(spec []byte) ([]byte, error) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(spec, &fields); err != nil || fields == nil || fields["revision"] != nil {
			return nil, fixError("FIX_INPUT_INVALID")
		}
		rev := iexecutor.RevisionInfo{GateName: "reviewer_feedback", Findings: []iexecutor.GateFinding{{Severity: "INFO", Message: p.input.FixFeedback}}}
		raw, err := json.Marshal(rev)
		if err != nil {
			return nil, err
		}
		fields["revision"] = raw
		return json.Marshal(fields)
	}}
}
