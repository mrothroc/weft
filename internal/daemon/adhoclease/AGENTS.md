# internal/daemon/adhoclease — agent orientation

The host-owned lease authority for ad hoc runs: grants, renewal, fencing, effect
admission and per-lease workspaces, stored in the project's `daemon.db`. Lease
semantics: [worker-lease-lifecycle.md](../../../docs/architecture/worker-lease-lifecycle.md).

- **No write after loss.** Every physical effect goes through the grant's generation
  check. A stale generation cannot pass `WithGrantEffect` after `Fence`, and a test
  proves it by removing the predicate. Keep that test.
- **Store contention is transient, never loss.** `Store.Renew` and `Store.check`
  share one classifier:
  - `SQLITE_BUSY`/`LOCKED` and qualified caller cancellation are a bound
    `RenewalTransientError`: the effect is denied and confirmed authority is not
    extended by the failed attempt.
  - A missing row or an identity or generation mismatch is a definite loss.
  - Any other error stays a loss, failing closed.
- **Continuity has one acquisition, validation and publication owner:**
  `withContinuityValidation`. Route gates, writers, lookup, rotation and opening
  through it, including failures before the native lock is acquired. Borrow its
  scoped context for nested work; a boolean is not proof that the lock is held.
  The source guard detects references bypassing this boundary.
- **Unavailable continuity is unresolved, not validated.** A qualified transient
  denies the current effect and grants no time. Renewal must resolve it under the
  native lock and retain that lock through its UPDATE. Hard failures quarantine;
  ordinary rotation-policy refusals are operation results, not integrity evidence.
  Older success cannot clear a newer failed validation.
- **Classify the whole error tree at the operation boundary.** A hard or unknown
  sibling defeats transience. Context sentinels need the supplied context's
  captured cancellation outcome; an internal deadline cannot borrow a later
  caller cancellation. Preserve causes and fail closed on traversal exhaustion.
- **The renewal connection deliberately has no busy wait.** The SQLite driver's busy
  wait ignores context cancellation (measured: it returned 509 ms after cancel against
  a 500 ms timeout), so a busy wait would break prompt cancellation. The worker retries
  the immediate BUSY within the confirmed deadline instead. Do not add `busy_timeout`
  to that connection.
- **After a confirmed terminal, a late renewal recorder is a no-op.** It must not turn
  the confirmed outcome into an error. Revoked and expired authority still refuse.
