package app

import (
	"fmt"
	"sync"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type daemonBindingLatch struct {
	mu       sync.Mutex
	manager  *plugin.PluginManager
	bindings []plugin.ComponentBinding
	changed  *plugin.DaemonBindingsChangedError
}

func (l *daemonBindingLatch) check(surface string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed != nil {
		return l.changed
	}
	components := make([]string, 0, len(l.bindings))
	for _, binding := range l.bindings {
		components = append(components, binding.Component)
	}
	current := l.manager.ComponentBindings(components...)
	for i, old := range l.bindings {
		if !old.Same(current[i]) {
			nextOwner := current[i].Owner
			if current[i].Preferred != "" && current[i].Preferred != nextOwner {
				nextOwner = current[i].Preferred
			}
			l.changed = &plugin.DaemonBindingsChangedError{Surface: surface + "/" + old.Component, OldOwner: old.Owner, NewOwner: nextOwner, Reason: old.ChangeReason(current[i])}
			return l.changed
		}
	}
	return nil
}

// ResolveDaemonRouting pins the component owners used by daemon collaborators.
// Other components (auth, gates, storage) keep their independent routing policy.
func ResolveDaemonRouting(router *plugin.ComponentRouter) (*plugin.ComponentRouter, error) {
	if router == nil {
		return nil, nil
	}
	if router.IsPinned() {
		return router, router.ValidateBindings("daemon")
	}
	return router.Manager().ResolveDaemonRouter(func() (*plugin.ComponentRouter, error) {
		return pinDaemonRouting(router)
	})
}

func pinDaemonRouting(router *plugin.ComponentRouter) (*plugin.ComponentRouter, error) {
	// Reusing a pinned router preserves the original latch rather than rebinding.
	if err := router.ValidateBindings("daemon"); err != nil {
		return nil, err
	}
	bindings := router.Manager().ComponentBindings("daemon", "workspace", "resources")
	for _, b := range bindings {
		if err := b.Validate(); err != nil {
			return nil, err
		}
	}
	if _, err := ResolveDaemonOwner(router, ""); err != nil {
		return nil, err
	}
	latch := &daemonBindingLatch{manager: router.Manager(), bindings: bindings}
	pinned := plugin.NewPinnedComponentRouter(router, bindings, latch.check)
	pinned.WatchBindingChanges()
	return pinned, nil
}

// DaemonOwnerMode describes only the selected daemon's declarations.
type DaemonOwnerMode struct {
	Owner                 string
	LocalLifecycle        bool
	RemoteFleet           bool
	RemoteEnqueue         bool
	PoolAdmissionCheck    bool
	ResolvePoolOptions    bool
	RemoteLifecycle       bool
	TrustedRemoteOperator bool
}

// ResolveDaemonOwner is shared by daemon composition, watch, and worker admission.
func ResolveDaemonOwner(router *plugin.ComponentRouter, root string) (DaemonOwnerMode, error) {
	var mode DaemonOwnerMode
	if router == nil {
		return mode, nil
	}
	if err := router.ValidateBindings("daemon owner"); err != nil {
		return mode, err
	}
	b := router.Binding("daemon")
	if err := b.Validate(); err != nil {
		return mode, err
	}
	mode.Owner = b.Owner
	mode.TrustedRemoteOperator = RemoteDaemonOperatorDeclared(b.Capabilities) && TrustedDaemonOperatorSource(b.Source, b.Dir, b.TransportKind, root)
	for _, c := range b.Capabilities {
		switch c.Name {
		case daemonproto.CapabilityResolvePoolOptions:
			mode.ResolvePoolOptions = true
		case daemonproto.CapabilityPoolAdmissionCheck:
			mode.PoolAdmissionCheck = true
		case "daemon:worker-lifecycle":
			mode.LocalLifecycle = mode.LocalLifecycle || c.Trust == "local"
			mode.RemoteLifecycle = mode.RemoteLifecycle || c.Trust == "cloud"
		case "daemon:worker-fleet":
			mode.RemoteFleet = mode.RemoteFleet || c.Trust == "cloud"
		}
	}
	if mode.LocalLifecycle && (mode.RemoteFleet || mode.RemoteLifecycle) {
		return mode, fmt.Errorf("daemon owner %s declares conflicting local and remote worker backends", b.Owner)
	}
	mode.RemoteEnqueue = mode.RemoteLifecycle || mode.RemoteFleet
	return mode, nil
}

// RemoteDaemonOperatorDeclared is the sole declaration/trust predicate used
// both before credential forwarding and after daemon-owner activation.
func RemoteDaemonOperatorDeclared(declarations []plugin.CapabilityDecl) bool {
	for _, decl := range declarations {
		if decl.Name == "daemon:worker-operator" && decl.Trust == "cloud" {
			return true
		}
	}
	return false
}
