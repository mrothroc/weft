package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

type namedPlacements struct {
	daemonRouter *plugin.ComponentRouter
	root         string
	discover     func(string) ([]plugin.DiscoveredPlugin, error)

	once         sync.Once
	resolver     *plugin.PlacementProviderResolver
	discoveryErr error
}

// newNamedPlacements builds the port without touching disk: every CLI boot
// builds daemon bindings, and boot already bounds its discovery passes.
// The inventory is read once, when a named placement is first resolved.
func newNamedPlacements(daemonRouter *plugin.ComponentRouter, root string) *namedPlacements {
	return &namedPlacements{daemonRouter: daemonRouter, root: root, discover: func(root string) ([]plugin.DiscoveredPlugin, error) {
		return plugin.Discover(root)
	}}
}

// placementResolver returns the resolver over disk installations only, the
// sole source of trusted placements. Disabled declarations stay in the
// inventory so resolution can distinguish them.
func (p *namedPlacements) placementResolver() (*plugin.PlacementProviderResolver, error) {
	p.once.Do(func() {
		inventory, err := p.discover(p.root)
		p.resolver = plugin.NewPlacementProviderResolver(p.daemonRouter.Manager(), p.root, inventory)
		p.discoveryErr = err
	})
	return p.resolver, p.discoveryErr
}

func (p *namedPlacements) ResolvePlacement(_ context.Context, name string) (dispatch.NamedPlacementProvider, error) {
	resolver, err := p.placementResolver()
	if err != nil {
		return dispatch.NamedPlacementProvider{}, fmt.Errorf("discovering placement providers: %w", err)
	}
	task := p.daemonRouter.Binding("daemon")
	binding, same, err := resolver.ResolveForTaskOwner(name, task)
	if err != nil {
		return dispatch.NamedPlacementProvider{}, err
	}
	provider := dispatch.NamedPlacementProvider{
		Owner: binding.Owner, Component: binding.Component, TaskOwner: task.Owner, SameOwner: same,
	}
	if !same {
		return provider, nil
	}

	manager := p.daemonRouter.Manager()
	storage := manager.ComponentBindings("storage")[0]
	if storage.Owner != "" {
		current, sameStorage, err := resolver.ResolveForTaskOwner(name, storage)
		if err != nil {
			return dispatch.NamedPlacementProvider{}, err
		}
		provider.SameOwner = sameStorage && binding.Same(current)
		if !provider.SameOwner {
			return provider, nil
		}
	}
	latch := &daemonBindingLatch{manager: manager, bindings: []plugin.ComponentBinding{binding, storage}}
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(manager), []plugin.ComponentBinding{binding}, func(surface string) error {
		if err := p.daemonRouter.ValidateBindings(surface); err != nil {
			return err
		}
		return latch.check(surface)
	})
	provider.ValidateBindings = router.ValidateBindings
	provider.Call = func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteComponent(plugin.WithPrivateDiagnostics(ctx), binding.Component, &plugin.Request{
			Type: plugin.TypeRequest, Method: method, Params: params, RequestID: uuid.NewString(),
		})
		if err != nil {
			return nil, err
		}
		return daemonproto.DecodeDaemonResponse(method, response)
	}
	return provider, nil
}

// gitSourceRevision is the dispatch SourceRevision port: the committed HEAD of
// the canonical project root, read with an environment that cannot redirect Git
// to another repository.
func gitSourceRevision(ctx context.Context, root string) (string, error) {
	env := os.Environ()
	clean := make([]string, 0, len(env)+3)
	for _, entry := range env {
		if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			clean = append(clean, entry)
		}
	}
	clean = append(clean, "GIT_CEILING_DIRECTORIES="+filepath.Dir(root), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	result := execproc.Run(ctx, execproc.Spec{
		Binary: "git", Args: []string{"-C", root, "rev-parse", "--verify", "HEAD^{commit}"},
		Env: clean, ReplaceEnv: true, WaitDelay: execproc.CLIWaitDelay, MaxCaptureBytes: 4096,
	})
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if result.Class != execproc.Success || result.StdoutTruncated {
		return "", errors.New("named placement requires a Git project with a committed HEAD")
	}
	return strings.TrimSpace(result.Stdout), nil
}
