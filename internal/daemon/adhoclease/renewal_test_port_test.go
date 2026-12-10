package adhoclease

import "database/sql"

// SwapRenewalForTest instruments the real driver only in the test archive.
func SwapRenewalForTest(store *Store, conn *sql.Conn) func() {
	previous := store.renewal
	store.renewal = conn
	return func() { store.renewal = previous }
}
