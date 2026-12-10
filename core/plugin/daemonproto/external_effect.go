package daemonproto

// ExternalEffectWorkspaceKindLabel describes the provisioner selected for a
// worker registration independently of its process-drain policy.
const (
	ExternalEffectWorkspaceKindLabel  = "external_effect_workspace_kind"
	ExternalEffectRuntimeLocatorLabel = "external_effect_runtime_locator"
	ExternalEffectWorkspaceManaged    = "managed_worktree"
	ExternalEffectWorkspaceTmpdir     = "tmpdir"
	ExternalEffectWorkspaceProject    = "project_root"
)

// WorkerAdmissionContractLabel describes the worker's bound admission path.
const (
	WorkerAdmissionContractLabel = "worker_admission_contract"
	WorkerAdmissionBoundLockAck  = "bound_lock_ack_v1"
)
