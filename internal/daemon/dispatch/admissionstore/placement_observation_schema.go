package admissionstore

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

const placementObservationSchemaKey = "placement_observation_schema_version"
const placementObservationSchemaVersion = "1"

// Attempt and sequence store canonical decimal text to retain the full
// unsigned wire range in SQLite, whose INTEGER type is signed.
const placementObservationSchema = `
CREATE TABLE dispatch_placement_terminal_observations (
    run_id TEXT NOT NULL PRIMARY KEY CHECK(length(run_id) BETWEEN 1 AND 512),
    kind TEXT NOT NULL CHECK(kind IN ('complete','fail','escalate')),
    attempt TEXT NOT NULL CHECK(length(attempt) BETWEEN 1 AND 20 AND attempt NOT GLOB '*[^0-9]*' AND attempt NOT LIKE '0%'),
    event_id TEXT NOT NULL CHECK(length(event_id) BETWEEN 1 AND 512),
    sequence TEXT NOT NULL CHECK(length(sequence) BETWEEN 1 AND 20 AND sequence NOT GLOB '*[^0-9]*' AND sequence NOT LIKE '0%'),
    receipt_digest TEXT NOT NULL CHECK(length(receipt_digest)=64),
    reported_result TEXT NOT NULL CHECK(reported_result IN ('','explicit_empty','over_size') AND (kind='complete' OR reported_result='')),
    provider_id TEXT NOT NULL CHECK(length(provider_id) BETWEEN 1 AND 512),
    observed_at TEXT NOT NULL CHECK(length(observed_at)=30)
);
`

func initializePlacementObservations(ctx context.Context, c *sql.Conn) error {
	var version string
	err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key=?", placementObservationSchemaKey).Scan(&version)
	if err == nil {
		if version != placementObservationSchemaVersion {
			return ErrConflict
		}
		// Readiness can fall through after a missing or wrong-type object.
		// Refuse to recreate a table whose marker says it already existed.
		ready, err := adhoclease.SchemaObjectsReady(ctx, c, placementObservationSchema)
		if err == nil && !ready {
			return ErrConflict
		}
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := c.ExecContext(ctx, placementObservationSchema); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?)", placementObservationSchemaKey, placementObservationSchemaVersion)
	return err
}
