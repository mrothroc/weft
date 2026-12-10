package mcp

func (t *DaemonTool) dispatchConfigSnapshot() (DispatchConfigSnapshot, error) {
	return t.dispatchService().SnapshotConfig()
}
