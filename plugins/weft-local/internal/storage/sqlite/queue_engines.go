package sqlite

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
)

// task_spec is historically a BLOB. Guard extraction with CASE, not AND
// short-circuit assumptions, so one malformed external row cannot poison polls.
const queueEngineExpression = `CASE WHEN json_valid(CAST(q.task_spec AS TEXT)) THEN CASE WHEN json_type(CAST(q.task_spec AS TEXT),'$.required_engine')='text' THEN json_extract(CAST(q.task_spec AS TEXT),'$.required_engine') END END`

// Retain duplicate-key candidates for typed diagnosis even when SQLite's first
// key does not match. Canonical mismatches stay excluded. json_each sees only
// top-level keys, and its input is independently guarded against malformed JSON.
const queueDuplicateEngineKeys = `(SELECT COUNT(*) FROM json_each(CASE WHEN json_valid(CAST(q.task_spec AS TEXT)) THEN CAST(q.task_spec AS TEXT) ELSE '{}' END) AS engine_fields WHERE engine_fields.key COLLATE NOCASE='required_engine') > 1`

func (l *SQLiteTaskLeaser) engineAdmissionSQL() (string, []any) {
	if len(l.engines) == 0 {
		return "0", nil
	}
	args := make([]any, len(l.engines))
	marks := make([]string, len(l.engines))
	for i, engine := range l.engines {
		args[i] = engine
		marks[i] = "?"
	}
	return "(" + queueEngineExpression + " IN (" + strings.Join(marks, ",") + ") OR " + queueDuplicateEngineKeys + ")", args
}

func (l *SQLiteTaskLeaser) payloadEngineAdmits(ctx context.Context, raw []byte, sqlEngine sql.NullString) bool {
	spec, err := queuepayloadspec.DecodeValidated(raw)
	if err != nil {
		return false
	}
	// SQLite reads the first duplicate key; encoding/json reads the last and
	// also recognizes case variants. Never grant a contradictory interpretation,
	// even when both names happen to be advertised. Do not log payloads/tokens.
	if !sqlEngine.Valid || spec.RequiredEngine != sqlEngine.String {
		l.parserDivergenceLog.Do(func() {
			l.logger.WarnContext(ctx, "queue engine parsers disagree; external payload skipped", "reason", "queue_engine_parser_divergence", "worker_id", l.workerID)
		})
		return false
	}
	return slices.Contains(l.engines, spec.RequiredEngine)
}
