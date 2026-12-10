package daemonproto

// The outside-decision extension is separately negotiated, and remains inactive
// until the complete owning provider and host composition are enabled together.
// Merely importing this package does not register or advertise a daemon method.
//
// The admitted worker authorization parent is (provider namespace, canonical
// admitted root, opaque provider admission key, run ID). It never uses a producer
// operation key, current worker attempt/generation, or historical origin as its
// key. Native acceptance binding and current attempt/generation/owner/token/root,
// expiry and revocation must all be checked inside each protected transaction.
// Codec equality establishes none of those authority facts. Scheduler conversion
// and its proposed public identity lookup must land before activation; this
// package deliberately defines no scheduler-specific execution authority.
//
// SelectionAuthorize serializes the exact event slot and digests with revocation
// and expiry at the acquisition owner, then retains its original immutable
// receipt for the authority lifetime. Core may import that exact receipt after
// revocation, but cannot publish a new effect based on it. Publication performs
// its own current native authority check. Signed ad hoc selection remains inside
// host authority's native transaction; the provider selection method refuses it.
//
// Historical reads require an independently authenticated current audit/recovery
// principal on the pinned provider session. The request source, stable admission
// tuple, receipt ID and expired lease are correlation, never credentials. Empty
// receipt_id requests exact outcome/event/digest lookup after a lost reply; it
// grants no additional read or write rights. Unavailable reads remain pending.
//
// Context is one owner snapshot, including entity status, selected decision,
// identity, revision and eligibility policy. Its opaque context_revision is
// recomputed/validated under the native reservation writer along with exclusive
// decision consumption. Inventory pages share a snapshot-bound cursor and count;
// expiry refuses rather than merging snapshots. Inventory cannot admit work.
//
// Existing lifecycle and settlement wire unions and canonical digest preimages
// are unchanged. The new reservation metadata validator is explicitly opt-in;
// providers must not advertise the context contract before native freshness
// checks, receipts, historical-read policy and every required method exist.
