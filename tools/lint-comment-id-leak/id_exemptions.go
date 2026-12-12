package main

// treeIDExempt is the only escape from the whole-tree ID rule: exact
// (path, value) pairs, each with its reason. A value is listed only after it
// was checked against the project store and found NOT to be a work-item ID
// (a value of 20+ digits cannot be one: entity IDs are int64). There are no
// wildcards: the same value at another path, or another value in a listed
// file, still fails.
var treeIDExempt = map[string]map[string]string{
	".githooks/pre-push": {
		"0000000000000000000000000000000000000000": "git's all-zero object name for a deleted ref",
	},
	"core/executor/run_session_locator_test.go": {
		"0000000000000000000000000000000000000000000000000000000000000000": "all-zero sha256 fixture",
	},
	"core/executor/workspace_external_effect_attribution_match_test.go": {
		"1111111111111111111111111111111111111111": "repeated-digit commit SHA fixture",
		"2222222222222222222222222222222222222222": "repeated-digit commit SHA fixture",
		"3333333333333333333333333333333333333333": "repeated-digit commit SHA fixture",
	},
	"core/executor/workspace_external_effect_baseline_availability_test.go": {
		"1111111111111111111111111111111111111111": "repeated-digit commit SHA fixture",
	},
	"core/plugin/daemonproto/conformancetest/testdata/process_recovery_vectors.json": {
		"9223372036854775806": "int64 max minus one, an overflow-boundary vector",
	},
	"core/plugin/daemonproto/process_drain_test.go": {
		"18446744073709551615": "uint64 max, an overflow-boundary input",
	},
	"core/plugin/daemonproto/process_hold_release_test.go": {
		"18446744073709551615": "uint64 max, an overflow-boundary input",
	},
	"core/plugin/daemonproto/process_recovery_test.go": {
		"22222222222242228222222222222222": "synthetic repeated-digit digest fixture",
	},
	"core/plugin/daemonproto/scheduler_lease_validation_test.go": {
		"0000000000000000000000000000000000000000000000000000000000000000": "all-zero sha256 fixture",
	},
	"core/process/definition_execution_timeout_test.go": {
		"999999999999999999999": "over-wide duration input that must be refused",
	},
	"core/process/definition_revision_rounds_test.go": {
		"999999999999999999999": "over-wide revision-round limit that must be refused",
	},
	"core/worker/workflow_result_test.go": {
		"1111111111111111111111111111111111111111": "repeated-digit commit SHA fixture",
	},
	"internal/cli/pluginproxy/serving_identity_test.go": {
		"9007199254740993123456789": "over-wide integer that must not round-trip through float64",
	},
	"internal/cli/testdata/old-collector-0934e0bbd/active.golden": {
		"0000000000000000000000000000000000000000000000000000000000000000": "all-zero forged generation marker in the old collector's golden output",
	},
	"internal/daemon/daemonproto/run_contract_test.go": {
		"18446744073709551616": "uint64 max plus one, an overflow input",
	},
	"internal/mcp/daemon_freshness_test.go": {
		"9007199254740993123": "integer above 2^53 that must not round-trip through float64",
	},
	"internal/quest/store_migrate_test.go": {
		"00000000000000000000":      "zero-padded timestamp fixture",
		"000000000000000000000":     "zero-padded timestamp fixture",
		"0000000000000000000000000": "zero-padded timestamp fixture",
	},
	"internal/redaction/policy_filter_differential_test.go": {
		"0123456789012345678": "sequential-digit pattern input",
	},
	"internal/redaction/policy_filter_test.go": {
		"01234567890123456789": "sequential-digit pattern input",
	},
	"plugins/weft-local/internal/storage/sqlite/queue_acquisition.go": {
		"9223372036854775807": "int64 max, the SQLite integer bound",
	},
	"plugins/weft-local/internal/storage/sqlite/queue_poll_test.go": {
		"9223372036854775807": "int64 max, the SQLite integer bound",
	},
	"plugins/weft-local/internal/storage/sqlite/schema_migrations_v52_v53_test.go": {
		"9223372036854775808": "int64 max plus one, an overflow input",
	},
	"plugins/weft-local/internal/storeinit/pool_admission_migration_test.go": {
		"9223372036854775808": "int64 max plus one, an overflow input",
	},
	"test/e2e/internal/e2eutil/publication_fixture.go": {
		"1111111111111111111111111111111111111111": "repeated-digit commit SHA fixture",
	},
	"test/e2e/runtime/trust/main_test.go": {
		"1111111111111111111111111111111111111111": "repeated-digit commit SHA fixture",
	},
}
