package capstones

import (
	"testing"
)

func auSentinels(t *testing.T) {
	// Unlike AF D and AH's refusal sentinels, these have no new public artifact
	// to assert. A skip cannot be mistaken for a successful binary proof.
	for _, s := range []struct{ name, reason string }{
		{"tasks_rebuild", "c680413c: identical DDL factoring, no public loud-loss detector. sqlite/schema_lifecycle_constraints_migration_test.go: TestLifecycleRebuildCopySQL_PreservesEveryTaskColumn and TestMigrateTasksLifecycleConstraints_TrueBranchPreservesColumns pin both copy branches; no historical schema injected."},
		{"ac_hydration", "f26fa2e2: runtimeexecutor.TestSDLCHydrator_ParseStepsThreeStates pins successful hydration with internal slog warning; verification.TestParser_ThreeStates, TestParseSteps_ThreeStates and TestVerifier_ThreeStatesAtCallBoundary pin parser errors. Internal logs are not capstone artifacts; this does not prove external warning delivery or refusal."},
		{"gitignore", "b112f7c1: repository .gitignore belongs to Git check-ignore, not the shipped binary. No dedicated landed unit test identified; ignore behavior unproved here."},
		{"nonnull", "7b410f47: internal/install.TestInspectClaudeCodeAssetsIndexNeverNilWithoutError pins an existing nonnil/no-error invariant; no new binary behavior."},
		{"fixture_sql", "c9cd429c: sqlite/sqlitetest.TestForceTaskStatus_PreservesRowsAndPlantsForcedState, PreservesAddedColumnAndValue, PreservesIndexes, LeavesForeignKeysEnabled and TestDeriveShadowColumns_RefusesHiddenGeneratedColumn/RefusesUniqueConstraint/RefusesCollate/RefusesCompositePrimaryKey exercise a testing.T helper absent from the executable."},
		{"historical_guards", "e5c123db: sqlite.TestMigrateV23ToV24_PreservesEveryTaskColumn and TestMigrateV34ToV35_PreservesEveryReviewResultColumn are test-only historical-schema guards; no public state manufactured."},
		{"fixture_exec_errors", "3dcc848a: sqlite.TestRepairMalformedClaimedTasks_TxRollbackOnAuditFailure and TestMigration_HostStampedV33UpgradesToCurrentPluginVersion now check fixture Exec errors; no runtime change."},
		{"workflow_yaml", "Workflow cleanup landed in 316806d0 (on main), not in this branch. plugins/weft-local/workflows/gate_dimensions_contract_test.go: TestContractWorkflows_DeclareNoHandListedScoringDimensions and TestPluginWorkflows_DeclareNoHandListedScoringDimensions guard the shipped YAML; internal/cli/init_test.go: TestWeftInit_WorkflowLoadsBackAfterInit pins init output loading. These tests exist in that commit, not this branch. Not driven: removing unread keys changes no gate score or verdict that a binary could show."},
		{"noncanonical_severity", "ea04e663: internal/review.TestNonCanonicalSeverityIsPriced pins high versus HIGH. Local public design review emits canonical findings and cannot accept external severities; no SQL-injected findings or in-process scorer disguised as binary proof."},
		{"securityless_equivalence", "6edadf86: gates/design.TestAC1_NoHitRunExcludesSecurityByteIdentically compares pipeline without Security. CLI has no gate-removal switch; driven arithmetic is a specific fixture, not arbitrary byte-identical equivalence."},
		{"freshness_vocabulary", "66bc295e: internal/freshness.TestWireValuesAreFrozen, TestAllStatesIsTotalAndUnique and TestAllReasonsIsTotalAndUnique pin every unchanged literal. One stamped binary cannot force every provenance condition; driven wire arms cover only three reasons, not natural current or all source branches."},
	} {
		t.Run("sentinel_"+s.name, func(t *testing.T) { t.Skip("HONEST SENTINEL: " + s.reason) })
	}
}
