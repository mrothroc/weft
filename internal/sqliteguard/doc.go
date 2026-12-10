// Package sqliteguard supplies storage-owner maintenance fences and immutable
// migration metadata sessions. It owns no database or tables: declarations,
// migrations and table-ownership registration remain with each storage owner.
// Its home is a neutral host utility, with no plugin implementation imports.
//
// Ordinary reads check maintenance state on the same connection and snapshot
// as their data. Closing a cursor releases a transaction created by that read;
// borrowed transactions retain their existing owner. Prepared reads use the
// same boundary. Owner-installed triggers fence row effects under the writer,
// and schema repair checks the boundary under a writer reservation.
//
// Connection transaction bookkeeping follows successful control statements and
// resets on pool reuse. Initialization uses an immediate writer. Schema cleanup
// rolls back only without a successful commit. Driver hooks remain intact.
//
// Only storage owners may compose these primitives. Administrative callers use
// typed owner ports, not raw handles or cross-owner SQL. Metadata sessions fence
// each operation and replay by plan, phase and epoch; they grant no domain effect,
// activation or retirement authority. OwnerReadContext bypasses only read fences
// for authorized owner operations, never write triggers or effect validation.
package sqliteguard
