package plugin

// OnStorageChange registers a listener that is called when the storage
// component is activated or deactivated. Returns an unregister function.
func (pm *PluginManager) OnStorageChange(fn StorageListener) func() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.storageListeners == nil {
		pm.storageListeners = make(map[uint64]StorageListener)
	}
	id := pm.nextListenerID
	pm.nextListenerID++
	pm.storageListeners[id] = fn
	return func() {
		pm.mu.Lock()
		defer pm.mu.Unlock()
		delete(pm.storageListeners, id)
	}
}

// notifyStorageListeners calls all registered storage listeners.
// Must be called without holding pm.mu to avoid deadlocks.
func (pm *PluginManager) notifyStorageListeners(active bool) {
	pm.mu.Lock()
	listeners := make([]StorageListener, 0, len(pm.storageListeners))
	for _, fn := range pm.storageListeners {
		if fn != nil {
			listeners = append(listeners, fn)
		}
	}
	pm.mu.Unlock()

	for _, fn := range listeners {
		fn(active)
	}
}

// hasStorageProvider returns true if any active plugin provides storage.
// Must be called with pm.mu held.
func (pm *PluginManager) hasStorageProvider() bool {
	for _, mp := range pm.plugins {
		if mp.State == StateActive && mp.ActiveComps["storage"] {
			return true
		}
	}
	return false
}

// HasStorageProvider returns true if any active plugin provides a storage
// component. This is the exported, thread-safe version of hasStorageProvider.
func (pm *PluginManager) HasStorageProvider() bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.hasStorageProvider()
}
