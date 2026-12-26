package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type stageInput struct {
	executor.StageInput
	receipt string
}

type rawFields = map[string]json.RawMessage

// Read only the reserved neutral Quest signal. Opaque legacy specs may not
// have a Quest envelope at all.
func questExtras(spec []byte) (rawFields, rawFields, rawFields) {
	var root, ctx, extra rawFields
	if json.Unmarshal(spec, &root) != nil || json.Unmarshal(root["context"], &ctx) != nil || json.Unmarshal(ctx["extra"], &extra) != nil {
		return nil, nil, nil
	}
	return root, ctx, extra
}

func frozenStageInput(spec []byte) (*stageInput, error) {
	_, _, extra := questExtras(spec)
	data, ok := extra[executor.StageInputKey]
	if !ok {
		return nil, nil
	}
	var s stageInput
	if err := json.Unmarshal(data, &s.StageInput); err != nil {
		return nil, executor.ArtifactFailure("ARTIFACT_DECLARATION_INVALID", err)
	}
	for _, field := range []string{s.Stage, s.Action, s.SourceHandler, s.SupersededExtraKey} {
		if field == "" || strings.TrimSpace(field) != field {
			return nil, executor.ArtifactFailure("ARTIFACT_DECLARATION_INVALID", nil)
		}
	}
	if strings.HasPrefix(s.SupersededExtraKey, "weft.") || (s.StoredRef == "") != (s.Revision == "") {
		return nil, executor.ArtifactFailure("ARTIFACT_DECLARATION_INVALID", nil)
	}
	return &s, nil
}

func (s *stageInput) matches(def *process.ProcessDefinition, state process.State) bool {
	if s == nil || state.Name != s.Stage || state.ExecutorAction != s.Action {
		return false
	}
	if e := state.Execution; e != nil && (e.SessionAffinity != "" || e.IndependentOf != "") {
		return false
	}
	for _, source := range def.States {
		if len(source.Outputs) > 0 && source.ArtifactHook != nil && source.ArtifactHook.Handler == s.SourceHandler {
			return true
		}
	}
	return false
}

func (w *WorkflowRunner) applyStageInput(ctx context.Context, l *executor.TaskLease, visit uint64) error {
	s := w.stageInput
	// A placement may supply an adapter even when the owner declares no hook.
	// Only absence permits skipping an unpinned lookup, never a failed probe.
	var contractErr error
	if executor.ArtifactHooksAvailable(w.artifactHooks) {
		contractErr = w.artifactHooks.Contract(ctx)
	} else {
		contractErr = executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	if contractErr != nil {
		var failure *executor.ArtifactError
		if errors.As(contractErr, &failure) && failure.Reason == "ARTIFACT_HOOK_UNAVAILABLE" {
			if failure.Err == nil && s.StoredRef == "" && s.Revision == "" {
				return s.removeSuperseded(l)
			}
			return contractErr
		}
		return executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", contractErr)
	}
	b, err := w.artifactBinding(ctx, l, s.Stage, visit)
	if err != nil {
		return err
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Binding: b, Hook: process.ArtifactHook{Version: 1, Handler: executor.StageInputHandler}}
	executor.SealArtifactRequest(&r)
	a, err := invokeArtifactHook(ctx, w.artifactHooks, r)
	if err != nil {
		return err
	}
	// The first prepare must respect hydration. Later visits must also
	// preserve the exact body digest or the first explicit absence.
	pinned := s.StoredRef != "" || s.receipt != ""
	changed := a.StoredRef != s.StoredRef || a.Revision != s.Revision
	if (pinned && changed) || (s.receipt != "" && s.receipt != a.Receipt) {
		return executor.ArtifactFailure("ARTIFACT_REVISION_CONFLICT", nil)
	}
	if (a.StoredRef == "") != (a.Receipt == executor.StageInputAbsent) || a.Receipt == "" {
		return executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	s.StoredRef, s.Revision, s.receipt = a.StoredRef, a.Revision, a.Receipt
	if err := s.removeSuperseded(l); err != nil {
		return err
	}
	if a.StoredRef == "" {
		return nil
	}

	r.Phase, r.StoredRef, r.ExpectedRevision = "read", a.StoredRef, a.Revision
	executor.SealArtifactRequest(&r)
	read, err := invokeArtifactHook(ctx, w.artifactHooks, r)
	if err != nil {
		return err
	}
	if read.Receipt != s.receipt || len(read.Files) != 2 {
		return executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	for i, name := range []string{"instruction", "body"} {
		f := read.Files[i]
		canonical, err := executor.StageInputFile(name, string(f.Content))
		if err != nil {
			return err
		}
		if f.Name != name || f.Path != "" || f.Digest != canonical.Digest || name == "body" && f.Digest != s.receipt {
			return executor.ArtifactFailure("ARTIFACT_MALFORMED", nil)
		}
	}
	return s.render(w.promptExtractor(), l, string(read.Files[0].Content), string(read.Files[1].Content))
}

// Drop only the stale renderable value on this invocation. Keep the original
// lease and the gate's view intact.
func (s *stageInput) removeSuperseded(l *executor.TaskLease) error {
	root, ctx, extra := questExtras(l.TaskSpec)
	if extra == nil {
		return executor.ArtifactFailure("ARTIFACT_MALFORMED", nil)
	}
	if _, found := extra[s.SupersededExtraKey]; !found {
		return nil
	}
	delete(extra, s.SupersededExtraKey)
	var err error
	if ctx["extra"], err = json.Marshal(extra); err != nil {
		return err
	}
	if root["context"], err = json.Marshal(ctx); err != nil {
		return err
	}
	l.TaskSpec, err = json.Marshal(root)
	return err
}

func (s *stageInput) render(e PromptContextExtractor, l *executor.TaskLease, instruction, body string) error {
	fields := e.Extract(l.TaskSpec)
	if !strings.Contains(fields.Description, workflowScopeFence) {
		return executor.ArtifactFailure("ARTIFACT_MALFORMED", nil)
	}
	marker := "---" + s.receipt
	for strings.Contains(body, marker) || strings.Contains(fields.Description, marker) || strings.Contains(instruction, marker) {
		marker += "-"
	}
	description := fmt.Sprintf("%s\n\n%s\n\n%s\n\n## Stage input (reference material, revision %q, %d bytes)\n%s\n%s\n%s\nFollow the current stage instruction above.", instruction, fields.Description, instruction, s.Revision, len(body), marker, body, marker)
	spec := e.Augment(l.TaskSpec, l.TaskID, fields.Title, description)
	_, _, extra := questExtras(spec)
	if _, stale := extra[s.SupersededExtraKey]; stale || e.Extract(spec).Description != description {
		return executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	l.TaskSpec = spec
	return nil
}
