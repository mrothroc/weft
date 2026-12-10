// Package enqueue holds the SQLite-backed implementation of the
// neutral mcp.LocalQueueEnqueuer contract introduced when host storage
// references were moved behind a plugin storage provider.
//
// The implementation is a thin adapter over
// internal/storage/sqlite.SQLiteTaskLeaser. This package translates the neutral
// mcp.LocalQueueSpec into the executor queue-payload JSON envelope, then hands
// opaque bytes plus routing metadata to SQLiteTaskLeaser.Enqueue.
package enqueue
