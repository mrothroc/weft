package taskpolicy

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type fakeReleaseGetter struct {
	release *model.Release
	err     error
}

func (g fakeReleaseGetter) GetRelease(context.Context, string) (*model.Release, error) {
	if g.err != nil {
		return nil, g.err
	}
	return g.release, nil
}

func TestRequireReleaseInProgress(t *testing.T) {
	ctx := context.Background()
	getterErr := errors.New("store down")

	tests := []struct {
		name      string
		task      *model.Task
		getter    ReleaseGetter
		wantErr   bool
		wantIs    error
		wantCause error
	}{
		{
			name: "nil task allows",
		},
		{
			name:   "empty release allows",
			task:   &model.Task{ID: "task-empty"},
			getter: fakeReleaseGetter{release: &model.Release{ID: "rel-ignored", Status: "planned"}},
		},
		{
			name:    "nil getter blocks",
			task:    &model.Task{ID: "task-nil-getter", ReleaseID: "rel-1"},
			wantErr: true,
			wantIs:  model.ErrInvalid,
		},
		{
			name:   "in progress release allows",
			task:   &model.Task{ID: "task-ready", ReleaseID: "rel-ready"},
			getter: fakeReleaseGetter{release: &model.Release{ID: "rel-ready", Status: "in_progress"}},
		},
		{
			name:    "planned release blocks",
			task:    &model.Task{ID: "task-planned", ReleaseID: "rel-planned"},
			getter:  fakeReleaseGetter{release: &model.Release{ID: "rel-planned", Status: "planned"}},
			wantErr: true,
			wantIs:  model.ErrInvalid,
		},
		{
			// Getter returns (nil, nil): the release referenced by the task
			// does not exist. Must block with a clear error rather than panic
			// on a nil dereference.
			name:    "nil release blocks",
			task:    &model.Task{ID: "task-missing-rel", ReleaseID: "rel-missing"},
			getter:  fakeReleaseGetter{},
			wantErr: true,
			wantIs:  model.ErrInvalid,
		},
		{
			name:      "getter error propagates",
			task:      &model.Task{ID: "task-error", ReleaseID: "rel-error"},
			getter:    fakeReleaseGetter{err: getterErr},
			wantErr:   true,
			wantCause: getterErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := RequireReleaseInProgress(ctx, tt.task, tt.getter)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("RequireReleaseInProgress() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("RequireReleaseInProgress() = nil, want error")
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Fatalf("RequireReleaseInProgress() = %v, want errors.Is(..., %v)", err, tt.wantIs)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Fatalf("RequireReleaseInProgress() = %v, want errors.Is(..., %v)", err, tt.wantCause)
			}
		})
	}
}
