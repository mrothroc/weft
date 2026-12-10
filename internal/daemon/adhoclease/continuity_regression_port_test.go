package adhoclease

import (
	"context"
	"database/sql"
)

// These adapters expose production classification and state, not a second
// classifier or a simulated publication path.
func ClassifyContinuityFailureForTest(ctx context.Context, cause error) (string, string) {
	class := classifyStoreFailure(ctx, cause)
	return class.kind, class.category
}

func CaptureContinuityFailureForTest(ctx context.Context, cause error) error {
	return captureStoreFailure(ctx, cause)
}

func ContinuityStateForTest(s *Store) string {
	if s.quarantined.Load() {
		return "quarantined"
	}
	if s.continuityUnresolved.Load() {
		return "unresolved"
	}
	return "validated"
}

func SetContinuityUnresolvedForTest(s *Store) { s.continuityUnresolved.Store(true) }

func ContinuityIntegrityFailureForTest() error { return continuityFailure() }

func VerifyCommittedIssuerForTest(ctx context.Context, s *Store, q *sql.DB) error {
	_, err := checkedCommittedIssuer(ctx, q, s.continuity)
	return err
}

func WriteContinuityForTest(ctx context.Context, s *Store, fn func(*sql.Conn) error) error {
	return s.write(ctx, fn)
}
