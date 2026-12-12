package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreprocess "wefthq.dev/weft/core/process"
	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	taskservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// Release ordering comes only from explicit release dependencies, enforced at
// deploy by release_shipped (KB 17e65ab5, KB 93417419). train: and phase:
// labels block nothing.

// createDeployReadyRelease creates an in_progress release with one completed
// task and an APPROVED release-scoped code review, so only the dependency
// subcheck can block its deploy.
func createDeployReadyRelease(t *testing.T, transport *EmbeddedTransport, store storage.Store, projectID, name string, labels ...string) string {
	t.Helper()
	var release model.Release
	raw, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      name,
			Status:    "in_progress",
			Labels:    append([]string{"repo:" + currentRepoBase(t)}, labels...),
		},
	})
	if err != nil {
		t.Fatalf("create release %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, &release); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	task := seedDeployGateTask(t, store, projectID, release.ID, "the only task")
	setTaskStatusForDeployGate(t, transport, task.ID, model.TaskStatusCompleted)
	recordApprovedFixture(t, store, release.ID, "")
	return release.ID
}

func deployRelease(t *testing.T, transport *EmbeddedTransport, id string) error {
	t.Helper()
	_, err := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases", ID: id, Body: model.UpdateRelease{Status: stringPtr("deployed")},
	}, fixtureReviewRuntimeContext(t, "fixture-provider"))
	return err
}

func addReleaseDependency(t *testing.T, store storage.Store, dependent, blocker string) {
	t.Helper()
	if _, err := store.CreateReleaseDependency(context.Background(), model.CreateReleaseDependency{ReleaseID: dependent, DependsOnReleaseID: blocker}); err != nil {
		t.Fatalf("add release dependency %s -> %s: %v", dependent, blocker, err)
	}
}

// AC2 (i): a lower-phase sibling in the same train is undeployed and no
// dependency is declared; the higher-phase release deploys. Red at 3ad4dca1f,
// where a label-ordering subcheck refused it.
func TestDeployGate_LowerPhaseUndeployed_Passes(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	_ = createDeployReadyRelease(t, transport, store, projectID, "tp-phase-1", "train:tp", "phase:1")
	phase2 := createDeployReadyRelease(t, transport, store, projectID, "tp-phase-2", "train:tp", "phase:2")
	if err := deployRelease(t, transport, phase2); err != nil {
		t.Fatalf("phase-2 deploy refused behind an undeployed phase-1 sibling with no declared dependency: %v (labels block nothing, KB 17e65ab5)", err)
	}
}

// AC2 (ii): release A depends on undeployed B, so A's deploy is refused with
// a release_dependencies violation naming B; once B deploys, A deploys.
func TestDeployGate_ReleaseDependency_BlocksThenAllows(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	blocker := createDeployReadyRelease(t, transport, store, projectID, "dep-blocker")
	dependent := createDeployReadyRelease(t, transport, store, projectID, "dep-dependent")
	addReleaseDependency(t, store, dependent, blocker)

	pe := sendStorageErrAsProtocolError(t, transport, "update", plugin.EntityRequest{
		Entity: "releases", ID: dependent, Body: model.UpdateRelease{Status: stringPtr("deployed")},
	})
	if pe.Code != "GATE_BLOCKED" {
		t.Fatalf("expected GATE_BLOCKED while the depended-on release is undeployed, got code=%q msg=%s", pe.Code, pe.Message)
	}
	for _, want := range []string{"release_dependencies", "dep-blocker", blocker} {
		if !strings.Contains(pe.Message, want) {
			t.Errorf("refusal must contain %q, got: %s", want, pe.Message)
		}
	}
	if err := deployRelease(t, transport, blocker); err != nil {
		t.Fatalf("blocker deploy: %v", err)
	}
	if err := deployRelease(t, transport, dependent); err != nil {
		t.Fatalf("dependent deploy refused after its dependency deployed: %v", err)
	}
}

// --- direct evidence + gate tests -----------------------------------------

// deployVerdict runs the real deploy evidence builder and the real
// release_shipped gate. A builder error is itself a refusal.
func deployVerdict(t *testing.T, store storage.Store, releaseID string) (coregate.GateResult, error) {
	t.Helper()
	ctx := fixtureReviewContext(t, "fixture-provider")
	evidence, err := buildReleaseDeployEvidence(ctx, store, releaseID, taskservice.ReleaseTransitionIntent{})
	if err != nil {
		return coregate.GateResult{}, err
	}
	return runReleaseShippedGate(ctx, evidence)
}

func violationsOfType(res coregate.GateResult, typ string) []coregate.Violation {
	var out []coregate.Violation
	for _, v := range res.Violations {
		if v.Type == typ {
			out = append(out, v)
		}
	}
	return out
}

// requireDependencyRefusal asserts the deploy is refused BY the dependency
// subcheck, with a CRITICAL release_dependencies violation containing want.
func requireDependencyRefusal(t *testing.T, res coregate.GateResult, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("deploy evidence errored instead of refusing through the gate: %v", err)
	}
	vs := violationsOfType(res, "release_dependencies")
	if res.Passed || len(vs) != 1 || !strings.EqualFold(vs[0].Severity, "critical") {
		t.Fatalf("want one CRITICAL release_dependencies violation and a refused deploy; passed=%v violations=%+v", res.Passed, res.Violations)
	}
	if !strings.Contains(vs[0].Description, want) {
		t.Fatalf("release_dependencies reason must contain %q, got: %s", want, vs[0].Description)
	}
}

func requireNoDependencyRefusal(t *testing.T, res coregate.GateResult, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("deploy evidence: %v", err)
	}
	if vs := violationsOfType(res, "release_dependencies"); len(vs) != 0 {
		t.Fatalf("unexpected release_dependencies violation: %+v", vs)
	}
}

type depFixture struct {
	store     storage.Store
	dependent string
	blocker   string
}

func newDepFixture(t *testing.T, blockerStatus string) depFixture {
	t.Helper()
	_, store, projectID := newTestTransport(t)
	ctx := context.Background()
	blocker, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: projectID, Name: "the-blocker", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if blockerStatus != "" && blockerStatus != "in_progress" {
		if _, err := store.UpdateRelease(ctx, blocker.ID, model.UpdateRelease{Status: &blockerStatus}); err != nil {
			t.Fatalf("set blocker status %s: %v", blockerStatus, err)
		}
	}
	dependent, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: projectID, Name: "the-dependent", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	addReleaseDependency(t, store, dependent.ID, blocker.ID)
	return depFixture{store: store, dependent: dependent.ID, blocker: blocker.ID}
}

// AC2 (v): satisfaction follows the release lifecycle's success terminals.
func TestDeployEvidence_ReleaseDependencySatisfactionFollowsLifecycle(t *testing.T) {
	for _, tc := range []struct {
		status  string
		blocked bool
	}{
		{"in_progress", true},
		{"planned", true},
		{"cancelled", true},
		{"deployed", false},
		{"archived", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := newDepFixture(t, tc.status)
			got, err := f.store.GetRelease(context.Background(), f.blocker)
			if err != nil || got.Status != tc.status {
				t.Fatalf("fixture blocker status = %v (err %v), want %s", got, err, tc.status)
			}
			res, err := deployVerdict(t, f.store, f.dependent)
			if tc.blocked {
				requireDependencyRefusal(t, res, err, "the-blocker")
				requireDependencyRefusal(t, res, err, "remove_dep")
				return
			}
			requireNoDependencyRefusal(t, res, err)
		})
	}
}

// N5: a dependency satisfied by an archived (not deployed) blocker is named
// in the deploy record by a non-blocking INFO violation.
func TestDeployEvidence_ArchivedBlockerIsRecorded(t *testing.T) {
	f := newDepFixture(t, "archived")
	res, err := deployVerdict(t, f.store, f.dependent)
	requireNoDependencyRefusal(t, res, err)
	notes := violationsOfType(res, "release_dependencies_archived_blocker")
	if len(notes) != 1 || !strings.EqualFold(notes[0].Severity, "info") || !strings.Contains(notes[0].Description, "the-blocker") {
		t.Fatalf("want one INFO release_dependencies_archived_blocker naming the-blocker, got %+v", res.Violations)
	}
	deployed := newDepFixture(t, "deployed")
	res, err = deployVerdict(t, deployed.store, deployed.dependent)
	requireNoDependencyRefusal(t, res, err)
	if n := violationsOfType(res, "release_dependencies_archived_blocker"); len(n) != 0 {
		t.Fatalf("a deployed blocker must not produce an archived-blocker note: %+v", n)
	}
}

// faultStore injects the storage failures the dependency subcheck must refuse on.
type faultStore struct {
	storage.Store
	listDepsErr     error
	getReleaseFault map[string]func() (*model.Release, error)
}

func (s faultStore) ListReleaseDependencies(ctx context.Context, f storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	if s.listDepsErr != nil {
		return nil, s.listDepsErr
	}
	return s.Store.ListReleaseDependencies(ctx, f)
}

func (s faultStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	if fault, ok := s.getReleaseFault[id]; ok {
		return fault()
	}
	return s.Store.GetRelease(ctx, id)
}

var errInjected = errors.New("injected storage failure")

// AC2 (iii), (iv), (vi): every lookup failure fails CLOSED.
func TestDeployEvidence_ReleaseDependencyFailsClosed(t *testing.T) {
	nilNil := func() (*model.Release, error) { return nil, nil }
	fails := func() (*model.Release, error) { return nil, errInjected }
	for _, tc := range []struct {
		name  string
		build func(f depFixture) storage.Store
		want  string
	}{
		{"dependency list errors", func(f depFixture) storage.Store {
			return faultStore{Store: f.store, listDepsErr: errInjected}
		}, "could not list"},
		{"blocker lookup errors", func(f depFixture) storage.Store {
			return faultStore{Store: f.store, getReleaseFault: map[string]func() (*model.Release, error){f.blocker: fails}}
		}, "could not load depended-on release"},
		{"blocker lookup returns nil, nil", func(f depFixture) storage.Store {
			return faultStore{Store: f.store, getReleaseFault: map[string]func() (*model.Release, error){f.blocker: nilNil}}
		}, "not found"},
		{"subject release fails to load", func(f depFixture) storage.Store {
			return faultStore{Store: f.store, getReleaseFault: map[string]func() (*model.Release, error){f.dependent: fails}}
		}, "could not load the release"},
		{"subject release returns nil, nil", func(f depFixture) storage.Store {
			return faultStore{Store: f.store, getReleaseFault: map[string]func() (*model.Release, error){f.dependent: nilNil}}
		}, "could not load the release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDepFixture(t, "deployed")
			res, err := deployVerdict(t, tc.build(f), f.dependent)
			requireDependencyRefusal(t, res, err, tc.want)
		})
	}
}

// AC9 / N3 (vii): storeinit's empty-read view lists no dependencies, but a
// deploy evaluated on it refuses: the subject release cannot be loaded.
func TestDeployEvidence_EmptyReadStoreRefuses(t *testing.T) {
	ctx := storeinit.WithReadSnapshot(context.Background())
	handle := storeinit.NewLazyHandle(func() (storage.Store, error) {
		t.Fatal("the empty-read view must not open a store")
		return nil, nil
	}, nil)
	root, path := embeddedStoreProject(t)
	empty, err := handle.ResolveRead(ctx, path, storeinit.AbsentReadPolicy{ProjectRoot: root})
	if err != nil {
		t.Fatalf("resolve empty-read view: %v", err)
	}
	deps, err := empty.ListReleaseDependencies(context.Background(), storage.ReleaseDependencyFilter{ReleaseID: "r1"})
	if err != nil || len(deps) != 0 {
		t.Fatalf("empty-read view must list no dependencies: %v %v", deps, err)
	}
	res, err := deployVerdict(t, empty, "r1")
	if err == nil {
		requireDependencyRefusal(t, res, nil, "could not load the release")
	}
	if _, err := empty.UpdateRelease(context.Background(), "r1", model.UpdateRelease{Status: stringPtr("deployed")}); err == nil {
		t.Fatal("the empty-read view must refuse the deploy write")
	}
}

// AC9 / N3 (viii): an unavailable store refuses the deploy.
func TestDeployEvidence_StoreUnavailableRefuses(t *testing.T) {
	f := newDepFixture(t, "deployed")
	dir := t.TempDir()
	closed, err := sqlite.New(filepath.Join(dir, "closed.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	res, err := deployVerdict(t, closed, f.dependent)
	if err == nil && res.Passed {
		t.Fatal("deploy passed on a closed store")
	}
	if err == nil {
		requireDependencyRefusal(t, res, nil, "could not")
	}
}

// The satisfying set is READ from the release lifecycle definition, never
// hard-coded. Derive the expected set independently from the served YAML and
// compare; then show a lifecycle with a different success terminal changes the
// verdict.
func TestReleaseSuccessTerminalsComeFromTheLifecycle(t *testing.T) {
	def, err := coreprocess.ParseProcessYAML(workflows.MustRead("release-lifecycle"))
	if err != nil {
		t.Fatalf("parse served release-lifecycle: %v", err)
	}
	want := map[string]bool{}
	for name, state := range def.States {
		if state.Terminal && state.TerminalKind == coreprocess.TerminalKindSuccess {
			want[name] = true
		}
	}
	if len(want) == 0 {
		t.Fatal("the served release-lifecycle declares no success terminal; the loader assertion would be vacuous")
	}
	got, err := releaseSuccessTerminals()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("releaseSuccessTerminals() = %v, want the YAML-derived set %v", got, want)
	}

	// A fixture lifecycle whose success terminals differ from the served one
	// (archived is a failure, rolled_out is a success) changes the derived set,
	// and the dependency verdict follows that set: an archived blocker is no
	// longer satisfied.
	fixture := `process: {name: fixture-lifecycle}
initial: planned
states:
 - {name: planned}
 - {name: deployed, terminal: true, terminal_kind: success}
 - {name: rolled_out, terminal: true, terminal_kind: success}
 - {name: archived, terminal: true, terminal_kind: failure}
 - {name: cancelled, terminal: true, terminal_kind: failure}
transitions:
 - {from: planned, to: [deployed, rolled_out, archived, cancelled]}
`
	fixtureDef, err := coreprocess.ParseProcessYAML([]byte(fixture))
	if err != nil {
		t.Fatalf("parse fixture lifecycle: %v", err)
	}
	set := successTerminalsOf(fixtureDef)
	if !set["rolled_out"] || set["archived"] {
		t.Fatalf("fixture success terminals = %v, want rolled_out success and archived not", set)
	}
	ev := taskpolicy.EvaluateReleaseDependencies(
		&model.Release{ID: "a", Name: "dependent"},
		[]model.Release{{ID: "b", Name: "blocker", Status: "archived"}},
		set,
	)
	if !ev.Blocked {
		t.Fatal("an archived blocker must be blocked when the lifecycle does not call archived a success terminal")
	}
}
