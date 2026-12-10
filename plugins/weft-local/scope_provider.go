package weftlocal

import (
	"context"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

var _ daemon.ScopeProvider = (*SDLCScopeProvider)(nil)

// scopeStore is the narrow surface the release-scope frontier tracker needs
// from the plugin store: enumerate a release's tasks, advance a completed release
// to a terminal state, and read the release dependency graph. The concrete plugin
// store (storage.Store) satisfies it.
type scopeStore interface {
	ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error)
	UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error)
	ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error)
	ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error)
}

var _ scopeStore = (storage.Store)(nil)

// SDLCScopeProvider implements daemon.ScopeProvider using the SDLC release
// lifecycle. It wraps a FrontierTracker backed by a releaseScopeChecker that
// maps SDLC release states to neutral ScopeInfo/ScopeDep values.
type SDLCScopeProvider struct {
	tracker *scheduler.FrontierTracker
}

// NewSDLCScopeProvider constructs an SDLCScopeProvider backed by the given store.
func NewSDLCScopeProvider(store scopeStore) *SDLCScopeProvider {
	return &SDLCScopeProvider{
		tracker: scheduler.NewFrontierTracker(&releaseScopeChecker{store: store}),
	}
}

func (p *SDLCScopeProvider) CurrentScope() []string {
	return p.tracker.CurrentFrontier()
}

func (p *SDLCScopeProvider) Recompute(ctx context.Context) error {
	return p.tracker.Recompute(ctx)
}

func (p *SDLCScopeProvider) OnItemComplete(ctx context.Context, taskID, releaseID string) (bool, error) {
	return p.tracker.OnItemComplete(ctx, taskID, releaseID)
}

// releaseScopeChecker implements scheduler.ScopeChecker using SDLC release
// storage. It maps SDLC lifecycle state to the neutral scheduler contracts:
//   - IsScopeComplete: true when all tasks in the release are completed or cancelled
//   - AdvanceScopeOnCompletion: transitions the release to "deployed"
//   - GetAllScopes: maps each release to ScopeInfo{EligibleForWork, ResolvesDependents}
//
// Note: AdvanceScopeOnCompletion calls store.UpdateRelease directly (scheduler
// auto-completion path). This is intentionally separate from user-triggered
// release transitions that go through the gate-enforcing release service.
type releaseScopeChecker struct {
	store scopeStore
}

// sdlcTerminalStatuses are the SDLC release lifecycle states that count as
// "done" for dependency-resolution and frontier-exclusion purposes.
var sdlcTerminalStatuses = map[string]bool{
	"deployed":  true,
	"completed": true,
	"cancelled": true,
	"archived":  true,
}

func (c *releaseScopeChecker) IsScopeComplete(ctx context.Context, scopeID string) (bool, error) {
	tasks, err := c.store.ListTasks(ctx, storage.TaskFilter{ReleaseID: scopeID})
	if err != nil {
		return false, err
	}
	if len(tasks) == 0 {
		return false, nil
	}
	for _, task := range tasks {
		if task.Status != model.TaskStatusCompleted && task.Status != model.TaskStatusCancelled {
			return false, nil
		}
	}
	return true, nil
}

func (c *releaseScopeChecker) AdvanceScopeOnCompletion(ctx context.Context, scopeID string) error {
	status := "deployed"
	_, err := c.store.UpdateRelease(ctx, scopeID, model.UpdateRelease{Status: &status})
	return err
}

func (c *releaseScopeChecker) GetAllScopes(ctx context.Context) ([]scheduler.ScopeInfo, []scheduler.ScopeDep, error) {
	releases, err := c.store.ListReleases(ctx, storage.ReleaseFilter{IncludeArchived: true})
	if err != nil {
		return nil, nil, err
	}
	deps, err := c.store.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{})
	if err != nil {
		return nil, nil, err
	}

	scopes := make([]scheduler.ScopeInfo, 0, len(releases))
	for _, release := range releases {
		terminal := sdlcTerminalStatuses[release.Status]
		scopes = append(scopes, scheduler.ScopeInfo{
			ID:                 release.ID,
			EligibleForWork:    !terminal,
			ResolvesDependents: terminal,
		})
	}

	scopeDeps := make([]scheduler.ScopeDep, 0, len(deps))
	for _, dep := range deps {
		scopeDeps = append(scopeDeps, scheduler.ScopeDep{
			ScopeID:          dep.ReleaseID,
			DependsOnScopeID: dep.DependsOnReleaseID,
		})
	}

	return scopes, scopeDeps, nil
}
