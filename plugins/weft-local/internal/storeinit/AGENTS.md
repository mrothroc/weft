# plugins/weft-local/internal/storeinit — the store's one opener and lazy handle

Every read-write open of weft-local's SQLite store, and the lazy lifecycle around
it. Full doc:
[boot-and-store-safety.md § store lifecycle](../../../../docs/architecture/boot-and-store-safety.md#weft-local-store-lifecycle-one-opener-one-lazy-handle).

## What bites

- **`OpenSQLite` is the only read-write opener**, and it runs the plugin
  cohabitation migrations on every open. Do not open the store any other way; a
  second opener is how migrations get skipped. The read-only opener is separate
  and runs none.
- **`LazyHandle` latches only incompatible-schema errors** (`isFatalOpenError`).
  Everything else is retried on the next call. Do not cache a transient failure,
  and do not replace the mutex with a `sync.Once`: it records the attempt, not the
  outcome.
- **`Close` is terminal**, even before the first open: a closed handle never
  creates the database, and later access returns `ErrClosed`.
- **The success callback must not re-enter the handle**; it runs under the mutex,
  before the store is published.
- `plugins/weft-local/lazy_store.go` and `embeddedstorage` delegate here. Change
  the lifecycle in this package, not in a caller.
