package storage

import (
	"context"
	"wefthq.dev/weft/internal/sqliteguard"
)

// DecisionMigrationPlan is private owner maintenance metadata, not a daemon DTO.
type DecisionMigrationPlan = sqliteguard.Plan
type DecisionMigrationMapping = sqliteguard.Mapping
type DecisionMigrationState = sqliteguard.State
type DecisionMigrationRecord = sqliteguard.Record
type DecisionMigrationReceipt = sqliteguard.Receipt

// DecisionMigrationSession is sealed by the owner after validating plan/epoch.
// It grants metadata operations only; no task or acquisition effect is exposed.
type DecisionMigrationSession interface {
	State(context.Context) (DecisionMigrationState, error)
	Record(context.Context, DecisionMigrationRecord) error
	Receipt(context.Context, DecisionMigrationReceipt) error
	Advance(context.Context, string) error
}
type DecisionMigrationOwner interface {
	BeginDecisionMigration(context.Context, DecisionMigrationPlan) (DecisionMigrationSession, error)
	DecisionMigrationState(context.Context) (DecisionMigrationState, error)
	Close() error
}
