package adhoclease

import "database/sql"

func SwapWriterForTest(store *Store, db *sql.DB) func() {
	previous := store.db
	store.db = db
	return func() { store.db = previous }
}

// SwapCheckpointWriterForTest instruments the actual transition writer. Read
// failure fixtures independently replace store.db, not the witness's database.
func SwapCheckpointWriterForTest(store *Store, db *sql.DB) func() {
	previous := store.continuity.db
	store.continuity.db = db
	return func() { store.continuity.db = previous }
}
