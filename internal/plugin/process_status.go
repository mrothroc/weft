package plugin

// ProcessStatus is a snapshot of a plugin subprocess's identity and liveness.
// A transport that cannot report a process leaves Known false.
type ProcessStatus struct {
	PID   int
	Alive bool
	Known bool
}

// ProcessStatusReporter is implemented by a transport that can report the
// current state of its plugin subprocess without signaling or waiting on it.
type ProcessStatusReporter interface {
	ProcessStatus() ProcessStatus
}

// StorageProviderProcess returns the active storage provider's manifest name and
// the process status of its transport. A transport that does not implement
// ProcessStatusReporter yields a zero status (Known false). The transport handle
// is snapshotted under the router lock; the report itself runs outside it, so a
// transport's own lock is never nested under the router lock.
func (r *ComponentRouter) StorageProviderProcess() (name string, status ProcessStatus) {
	if r == nil || r.manager == nil {
		return "", ProcessStatus{}
	}
	r.mu.RLock()
	mp := r.findProvider("storage")
	if mp == nil || mp.Discovered.Manifest == nil {
		r.mu.RUnlock()
		return "", ProcessStatus{}
	}
	name = mp.Discovered.Manifest.Name
	target := mp.Transport
	r.mu.RUnlock()
	if reporter, ok := target.(ProcessStatusReporter); ok {
		status = reporter.ProcessStatus()
	}
	return name, status
}

// ProcessStatus reports the pid and liveness of the plugin subprocess from state
// the transport already tracks. It neither signals nor waits on the process: an
// exited child, or a reaper that has already closed waitDone, reads as not
// alive; every other started child reads as alive.
func (t *StdioTransport) ProcessStatus() ProcessStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cmd == nil || t.cmd.Process == nil {
		return ProcessStatus{}
	}
	status := ProcessStatus{PID: t.cmd.Process.Pid, Alive: !t.exited, Known: true}
	if status.Alive && t.waitDone != nil {
		select {
		case <-t.waitDone:
			status.Alive = false
		default:
		}
	}
	return status
}

// ProcessStatus forwards to the current inner stdio transport under the
// wrapper's lock, then reports from the inner transport's own state.
func (rt *RecoverableTransport) ProcessStatus() ProcessStatus {
	rt.mu.Lock()
	transport := rt.transport
	rt.mu.Unlock()
	if transport == nil {
		return ProcessStatus{}
	}
	return transport.ProcessStatus()
}
