package service

import (
	"context"
	"errors"
	"syscall"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type recoveringPatternProvider struct {
	coreprocess.ProcessProvider
	calls int
}

func (p *recoveringPatternProvider) GetPattern(ctx context.Context, name string) ([]byte, error) {
	p.calls++
	if p.calls == 1 {
		return nil, syscall.EIO
	}
	return p.ProcessProvider.GetPattern(ctx, name)
}

func TestWorkflowStartStateTransientLoadIsNotCached(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(nil, t.TempDir())
	p := &recoveringPatternProvider{ProcessProvider: lookup.provider}
	lookup.provider = p
	task := &model.Task{ID: "t"}
	if _, _, err := lookup.ResolvedProcessForTask(t.Context(), task); !errors.Is(err, syscall.EIO) {
		t.Fatalf("first error=%v", err)
	}
	for range 2 {
		_, def, err := lookup.ResolvedProcessForTask(t.Context(), task)
		if err != nil || def.Empty() || p.calls != 2 {
			t.Fatalf("want cached recovery, calls=%d err=%v", p.calls, err)
		}
	}
}

func TestWorkflowStartStateProjectAbsenceKeepsDefault(t *testing.T) {
	getter := &fakeProjectGetter{err: model.ErrNotFound}
	lookup := NewWorkflowProcessDefinitionLookup(getter, t.TempDir())
	task := &model.Task{ID: "task", ProjectID: "project"}
	_, def, err := lookup.ResolveWorkflowStart(t.Context(), task)
	if err != nil || def.Name() != model.TaskProcessName {
		t.Fatalf("default=%q err=%v", def.Name(), err)
	}
	getter.err = model.ErrServiceUnavailable
	_, def, err = lookup.ResolveWorkflowStart(t.Context(), task)
	if !errors.Is(err, getter.err) || !def.Empty() {
		t.Fatalf("cached default masked failed read: %v", err)
	}
}
