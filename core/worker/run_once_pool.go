package worker

// runOnceExecutor projects pool configuration; identity and admission stay with
// the captured acquisition. Pool lifecycle control never becomes a report sink.
func (w *WorkerLoop) runOnceExecutor() *RunOnceExecutor {
	return NewRunOnceExecutor(RunOnceConfig{CompletionEvidenceVersions: w.identity.CompletionEvidenceVersions, WrapSink: w.wrapSink, CapabilityFactory: w.capabilityFactory, Reporter: w.reporter, Provisioner: w.provisioner, EngineFactory: w.engineFactory, Gates: w.gateRunner, Workflow: w.workflowRunner, PromptContextExtractor: configuredPromptExtractor(w.workflowRunner), Checkpoints: w.checkpointStore, GateRetryMax: w.gateRetryMax, GateRetryBaseDelay: w.gateRetryBaseDelay, Locker: w.taskLocker, LockerID: w.identity.WorkerID, LossObserver: w.leaseLossObserver, heartbeatDriven: true, renewalPump: func(h *LeaseHandle, pump *renewalEventPump) {
		w.runs.mu.Lock()
		defer w.runs.mu.Unlock()
		if pump == nil {
			delete(w.runs.pumps, h)
			return
		}
		if w.runs.pumps == nil {
			w.runs.pumps = make(map[*LeaseHandle]*renewalEventPump)
		}
		w.runs.pumps[h] = pump
	}})
}

func configuredPromptExtractor(w *WorkflowRunner) PromptContextExtractor {
	if w == nil {
		return nil
	}
	return w.promptCtxExtractor
}
