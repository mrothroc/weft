// Escalation settlement extends lifecycle v1 without changing its unions.
// A provider advertising dispatch-escalation-settlement-v1 commits resolution,
// its required audit, irreversible consumption and immutable receipt together.
// Reserve co-commits an exclusive decision claim with session ownership; its
// begin.metadata requires escalation_id, escalation_revision and
// settlement_contract. Release/abandon clears only its own unaccepted claim;
// acceptance makes consumption irreversible. All competing answer/edit/delete
// writers must respect that claim, including writers on other hosts/roots.
// Current namespace/binding/generation/claim/token is checked before replay.
// Historical accepted Open/Read never revives a closed execution session.
// Receipts and consumption survive task/queue deletion, restart, compaction and
// snapshot rotation for the authority's lifetime. There is no receipt GC ack.
//
// Settlement digests use the package's existing canonical Go JSON profile.
// The exact preimage is {version:1,binding,command}; handle, effect ID and
// expected namespace are excluded, but still require separate authorization.
// All settlement DTO fields are required and non-null, including empty arrays
// and maps and explicit empty task_id for an all-task pending read. Like the
// moved lifecycle-v1 envelopes, any omitempty field permits omission, never
// explicit null. Raw open request digests instead preserve absent versus null;
// typed envelope tags determine omission before canonical hashing. This is not
// a different optional-field or canonicalization policy.
//
// Exactly-once at the portable boundary means immutable receipt identity,
// digest and correlated outcomes, not a physical storage update counter. The
// provider owns remote resolution; the host journals a fenced projection of
// its receipt. Uncertain acknowledgement never authorizes separate resolution
// plus acknowledgement writes, compensation of acceptance, or another run.
package daemonproto
