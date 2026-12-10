package dispatch

// Daemon-side AgentID + ExecutionSource constants used when opening sessions
// for in-process dispatch paths. These are deliberately daemon-local
// identities — the self-managed local worker has no external auth credential,
// and these strings make the audit story explicit: "this session was opened by
// the daemon, in the <enqueue|redispatch|worker> code path."
const (
	WorkSessionAgentEnqueue = "daemon:enqueue"
	// Coincides with the redispatch claim sentinel (daemonproto.RedispatchClaimant)
	// because both name the same actor, but is NOT aliased to it: this is one
	// member of a three-value family (enqueue/redispatch/worker) that also has
	// dot-separated Source twins, and the family renames as a unit. Aliasing a
	// single member would make the family inconsistent while coupling a session
	// label to a claim value the plugin compares.
	WorkSessionAgentRedispatch = "daemon:redispatch"
	WorkSessionAgentWorker     = "daemon:worker"

	WorkSessionSourceEnqueue    = "daemon.enqueue"
	WorkSessionSourceRedispatch = "daemon.redispatch"
	WorkSessionSourceWorker     = "daemon.worker"
)

// WorkSessionExtraKey is the key under which the session id is injected into
// Quest.Context.Extra before the spec is marshaled and shipped to a
// worker. Workers that observe the key may quote the value in their evidence +
// commit messages so the audit story closes end-to-end.
const WorkSessionExtraKey = "work_session_id"
