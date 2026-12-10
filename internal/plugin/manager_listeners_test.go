package plugin

import "testing"

func TestPluginManagerStorageListenersUnregisterDeletesEntries(t *testing.T) {
	pm := NewPluginManager()
	const listenerCount = 25

	unregister := make([]func(), 0, listenerCount)
	for range listenerCount {
		unregister = append(unregister, pm.OnStorageChange(func(bool) {}))
	}
	if got := len(pm.storageListeners); got != listenerCount {
		t.Fatalf("storage listener count after register = %d, want %d", got, listenerCount)
	}

	for _, unregisterOne := range unregister {
		unregisterOne()
	}
	if got := len(pm.storageListeners); got != 0 {
		t.Fatalf("storage listener count after unregister = %d, want 0", got)
	}
}

func TestPluginManagerStorageListenersChurnStaysBounded(t *testing.T) {
	pm := NewPluginManager()

	for i := 0; i < 1000; i++ {
		unregister := pm.OnStorageChange(func(bool) {})
		unregister()
		if got := len(pm.storageListeners); got != 0 {
			t.Fatalf("storage listener count after churn iteration %d = %d, want 0", i, got)
		}
	}
}

func TestPluginManagerOwnershipListenersUnregisterDeletesEntries(t *testing.T) {
	pm := NewPluginManager()
	const listenerCount = 25

	unregister := make([]func(), 0, listenerCount)
	for range listenerCount {
		unregister = append(unregister, pm.OnOwnershipChange(func([]OwnershipChange) {}))
	}
	if got := len(pm.ownershipListeners); got != listenerCount {
		t.Fatalf("ownership listener count after register = %d, want %d", got, listenerCount)
	}

	for _, unregisterOne := range unregister {
		unregisterOne()
	}
	if got := len(pm.ownershipListeners); got != 0 {
		t.Fatalf("ownership listener count after unregister = %d, want 0", got)
	}
}

func TestPluginManagerOwnershipListenersChurnStaysBounded(t *testing.T) {
	pm := NewPluginManager()

	for i := 0; i < 1000; i++ {
		unregister := pm.OnOwnershipChange(func([]OwnershipChange) {})
		unregister()
		if got := len(pm.ownershipListeners); got != 0 {
			t.Fatalf("ownership listener count after churn iteration %d = %d, want 0", i, got)
		}
	}
}
