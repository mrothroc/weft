package maintenance

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type hostCohortKey struct{}

// hostDirectory follows the runtime owner, including explicit runtime overrides.
// Owner-store fences remain independent of this deny-only runtime index.
func hostDirectory(inputs ...runtimepath.Inputs) (string, error) {
	layout, err := runtimepath.Current(inputs...)
	if err != nil {
		return "", err
	}
	return filepath.Join(layout.Root, "maintenance"), nil
}
func hostRegistry(inputs ...runtimepath.Inputs) (*Registry, error) {
	layout, err := runtimepath.Current(inputs...)
	if err != nil {
		return nil, err
	}
	if err := runtimepath.EnsureRoot(layout); err != nil {
		return nil, err
	}
	return NewRegistry(filepath.Join(layout.Root, "maintenance"))
}

// StartHost enrolls before any creating startup or plugin activation. Before
// owner inventory certifies source identities, host scopes are unclassified:
// any live intent refuses them, including an apparently unrelated root.
// The returned finish belongs after handles, finalizers and children are joined.
func StartHost(ctx context.Context, root, role string, supplied ...runtimepath.Inputs) (context.Context, func() error, error) {
	if len(supplied) == 0 {
		supplied = []runtimepath.Inputs{runtimepath.CaptureProcess().Paths}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if !nativeCohortsSupported() {
		return ctx, func() error { return nil }, unsupportedHostStartup(supplied...)
	}
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return nil, nil, err
		}
	}
	root, rootErr := filepath.Abs(root)
	if rootErr != nil {
		return nil, nil, rootErr
	}
	return startHost(ctx, nil, root, role, supplied...)
}

func startHost(ctx context.Context, registry *Registry, root, role string, supplied ...runtimepath.Inputs) (context.Context, func() error, error) {
	if role == "" {
		return nil, nil, refuse("", "missing cohort role")
	}
	if parent, _ := ctx.Value(hostScopeKey{}).(*hostScope); parent != nil {
		joined, finish, err := joinHostScope(ctx, parent, registry, root, supplied...)
		if !errors.Is(err, errHostCohortInactive) {
			return joined, finish, err
		}
	}
	if registry == nil {
		var err error
		registry, err = hostRegistry(supplied...)
		if err != nil {
			return nil, nil, err
		}
	}
	lease, err := registry.Enroll(ctx, Interest{Root: root}, role, false, "")
	if err != nil {
		return nil, nil, err
	}
	return bindHostScope(ctx, lease, root)
}

// CloseHostIntake closes a live scope before its handles are torn down. It does
// not claim that the handles, in-flight calls or child processes have drained.
func CloseHostIntake(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if scope, _ := ctx.Value(hostScopeKey{}).(*hostScope); scope != nil {
		return scope.closeIntake(ctx)
	}
	lease, _ := ctx.Value(hostCohortKey{}).(*Lease)
	if lease == nil {
		return nil
	}
	return lease.CloseIntake(ctx)
}

// EnterHost fences late and dynamic-root calls before routing or opening a
// source. A context without a scope enrolls an independent request lifetime.
func EnterHost(ctx context.Context, root string) (func() error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if scope, _ := ctx.Value(hostScopeKey{}).(*hostScope); scope != nil {
		return scope.enter(ctx, root)
	}
	lease, _ := ctx.Value(hostCohortKey{}).(*Lease)
	if lease == nil {
		_, finish, err := StartHost(ctx, root, "request")
		return finish, err
	}
	if root == "" {
		root = lease.record.Interests[0].Root
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return lease.Enter(ctx, Interest{Root: root})
}

// PendingStart retains the pre-fork interest until an identity-enrolled child
// takes over or the launcher proves it never started. An abandoned launch stays
// blocking; elapsed time and a stop signal never remove it.
type PendingStart struct{ lease *Lease }

func PrepareHostStart(ctx context.Context, root, role string, supplied ...runtimepath.Inputs) (*PendingStart, error) {
	if len(supplied) == 0 {
		supplied = []runtimepath.Inputs{runtimepath.CaptureProcess().Paths}
	}

	if !nativeCohortsSupported() {
		if err := unsupportedHostStartup(supplied...); err != nil {
			return nil, err
		}
		return &PendingStart{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	root, rootErr := filepath.Abs(root)
	if rootErr != nil {
		return nil, rootErr
	}
	registry, err := hostRegistry(supplied...)
	if err != nil {
		return nil, err
	}
	lease, err := registry.Enroll(ctx, Interest{Root: root}, role, true, "")
	if err != nil {
		return nil, err
	}
	return &PendingStart{lease: lease}, nil
}
func (p *PendingStart) ID() string {
	if p.lease == nil {
		return ""
	}
	return p.lease.record.ID
}
func (p *PendingStart) NotStarted(ctx context.Context) error {
	if p.lease == nil {
		return nil
	}
	return p.lease.change(ctx, func(_ *cohortIndex, r *cohortRecord) error {
		if !r.Pending || p.lease.activity.inFlight != 0 || p.lease.activity.poison != nil {
			return refuse("", "start already transferred")
		}
		r.Pending = false
		r.Closing = true
		r.Finished = true
		return nil
	})
}
func (p *PendingStart) HandOff(ctx context.Context, pid int) error {
	if p.lease == nil {
		return nil
	}
	child := ""
	if err := p.lease.registry.update(ctx, func(index *cohortIndex) error {
		for _, r := range index.Cohorts {
			if r.Parent == p.ID() && r.PID == pid {
				if child != "" {
					return refuse("", "ambiguous child enrollment")
				}
				child = r.ID
			}
		}
		if child == "" {
			return refuse("", "child has not enrolled")
		}
		return nil
	}); err != nil {
		return err
	}
	return p.lease.HandOff(ctx, child)
}

// StartHostChild enrolls the child before it may create runtime resources. The
// parent id is correlation only; the live parent birth and PID are checked too.
func StartHostChild(ctx context.Context, root, role, parent string, supplied ...runtimepath.Inputs) (context.Context, func() error, error) {
	if len(supplied) == 0 {
		supplied = []runtimepath.Inputs{runtimepath.CaptureProcess().Paths}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if !nativeCohortsSupported() {
		return ctx, func() error { return nil }, unsupportedHostStartup(supplied...)
	}
	if parent == "" {
		return StartHost(ctx, root, role, supplied...)
	}
	root, rootErr := filepath.Abs(root)
	if rootErr != nil {
		return nil, nil, rootErr
	}
	registry, err := hostRegistry(supplied...)
	if err != nil {
		return nil, nil, err
	}
	err = registry.update(ctx, func(index *cohortIndex) error {
		r, ok := index.Cohorts[parent]
		if !ok || r.PID != os.Getppid() {
			return refuse("", "pending parent identity mismatch")
		}
		live, probeErr := procidentity.Probe(r.PID)
		if probeErr != nil || !r.Identity.Matches(live) {
			return refuse("", "pending parent birth unverifiable")
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	lease, err := registry.Enroll(ctx, Interest{Root: root}, role, false, parent)
	if err != nil {
		return nil, nil, err
	}
	return bindHostScope(ctx, lease, root)
}

// Share the existing process-pipe shutdown bound. Expiry is not drain evidence:
// Wait retains an unfinished record whenever the operation count cannot reach zero.
func hostLeaseFinish(lease *Lease) func() error {
	var once sync.Once
	var finishErr error
	return func() error {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), execproc.CLIWaitDelay)
			defer cancel()
			finishErr = lease.finishJoined(ctx)
			reportHostFinish(lease, finishErr)
		})
		return finishErr
	}
}

func reportHostFinish(lease *Lease, err error) {
	if err != nil {
		slog.Error("maintenance cohort teardown remains unproven", "cohort_id", lease.record.ID, "error", err)
	}
}
