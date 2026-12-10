package daemonproto

import "wefthq.dev/weft/core/plugin/daemonproto"

// BoundWorkerWorkflowStateParams adds host execution authority to the public traversal payload.
type BoundWorkerWorkflowStateParams struct {
	daemonproto.WorkerExecutionBinding
	daemonproto.WorkerWorkflowStateParams
}
