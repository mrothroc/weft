package worker

import coreworker "wefthq.dev/weft/core/worker"

type WorkerLoop = coreworker.WorkerLoop
type TaskLocker = coreworker.TaskLocker

// PersistentProjectProvisioner is re-exported so callers can construct
// the persistent provisioner without taking a direct dependency on
// core/worker.
type PersistentProjectProvisioner = coreworker.PersistentProjectProvisioner

const (
	ProjectRootLabel = coreworker.ProjectRootLabel
)

var (
	NewWorkerLoop                   = coreworker.NewWorkerLoop
	NewPersistentProjectProvisioner = coreworker.NewPersistentProjectProvisioner
)
