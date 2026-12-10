package plugin

import (
	"strings"
	"sync"
	"testing"
)

func TestComponentBinding_RepeatedWatchKeepsOneListener(t *testing.T) {
	pm := NewPluginManager()
	router := NewPinnedComponentRouter(NewComponentRouter(pm), nil, func(string) error { return nil })
	router.WatchBindingChanges()
	router.WatchBindingChanges()
	t.Cleanup(router.releaseBindingListener)
	pm.mu.Lock()
	count := len(pm.ownershipListeners)
	pm.mu.Unlock()
	if count != 1 {
		t.Fatalf("live ownership listeners after two watches = %d, want 1", count)
	}
}

func TestComponentBinding_ConcurrentWatchKeepsOneListener(t *testing.T) {
	pm := NewPluginManager()
	router := NewPinnedComponentRouter(NewComponentRouter(pm), nil, func(string) error { return nil })
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 10 {
				router.WatchBindingChanges()
			}
		}()
	}
	close(start)
	wg.Wait()
	t.Cleanup(router.releaseBindingListener)
	pm.mu.Lock()
	count := len(pm.ownershipListeners)
	pm.mu.Unlock()
	if count != 1 {
		t.Fatalf("live ownership listeners after concurrent watches = %d, want 1", count)
	}
}

func TestComponentBinding_CloseClearsCachedRouter(t *testing.T) {
	pm := NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	creates := 0
	create := func() (*ComponentRouter, error) {
		creates++
		router := NewPinnedComponentRouter(NewComponentRouter(pm), nil, func(string) error { return nil })
		// Production factories watch while ResolveDaemonRouter holds daemonRoutingMu.
		router.WatchBindingChanges()
		return router, nil
	}
	router, err := pm.ResolveDaemonRouter(create)
	if err != nil {
		t.Fatal(err)
	}
	pm.closeDaemonRouting()
	if pm.daemonRouter != nil {
		t.Fatal("closeDaemonRouting retained cached router; want nil")
	}
	pm.mu.Lock()
	count := len(pm.ownershipListeners)
	pm.mu.Unlock()
	if count != 0 || router.releaseBindingListener != nil {
		t.Fatalf("after close: listeners=%d release=nil:%v; want listener released", count, router.releaseBindingListener == nil)
	}
	again, err := pm.ResolveDaemonRouter(create)
	if err != nil || again == router || creates != 2 {
		t.Fatalf("resolve after close: same router=%v creates=%d err=%v; want new scope and second factory call", again == router, creates, err)
	}
}

func TestComponentBinding_AfterManagerCloseValidatesFreshScope(t *testing.T) {
	pm := pinnedRouterTestManager(t, "daemon")
	t.Cleanup(func() { _ = pm.Close() })
	creates := 0
	var fresh *ComponentRouter
	create := func() (*ComponentRouter, error) {
		creates++
		bindings := pm.ComponentBindings("daemon")
		fresh = NewPinnedComponentRouter(NewComponentRouter(pm), bindings, func(string) error { return bindings[0].Validate() })
		if err := fresh.ValidateBindings("daemon"); err != nil {
			return fresh, err
		}
		fresh.WatchBindingChanges()
		return fresh, nil
	}
	before, err := pm.ResolveDaemonRouter(create)
	if err != nil {
		t.Fatal(err)
	}
	if !before.HasDaemonProvider() {
		t.Fatal("initial scope has no active daemon provider")
	}
	if err := pm.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := pm.ResolveDaemonRouter(create)
	if creates != 2 || after == before || after != fresh || err == nil || !strings.Contains(err.Error(), "owner component-provider unavailable") {
		t.Fatalf("resolve after Close: same scope=%v creates=%d error=%v; want fresh scope refusing inactive owner", after == before, creates, err)
	}
	if after.HasDaemonProvider() || pm.daemonRouter != nil {
		t.Fatal("inactive provider exposed or rejected scope cached after Close")
	}
}
