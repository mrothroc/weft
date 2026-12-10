package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// Frozen historical SQL: the caller owns transaction and version stamping.
type repairSession struct {
	id, taskID, root, source, status, invalid string
	metadata                                  map[string]string
	started, updated                          time.Time
	completed                                 sql.NullString
	taskExists                                bool
	dispatchReserved                          bool
}
type repairQueue struct {
	id, taskID, root, status, sessionID, holder string
	terminal, expiry                            sql.NullString
}
type repairCounts struct {
	ActiveScanned     int                 `json:"active_scanned"`
	ClosedApplied     int                 `json:"closed_applied"`
	PreservedTotal    int                 `json:"preserved_total"`
	ClosedByReason    map[string]int      `json:"closed_by_reason"`
	PreservedByReason map[string]int      `json:"preserved_by_reason"`
	TerminalStatuses  map[string]int      `json:"terminal_status_counts"`
	Samples           map[string][]string `json:"sample_session_ids"`
	Truncated         map[string]int      `json:"truncated_samples"`
	QueueQuiescent    int                 `json:"queue_quiescent"`
	LiveLease         int                 `json:"live_lease"`
	QueueUnknown      int                 `json:"queue_observation_unknown"`
}
type repairSummary map[string]*repairCounts

func (s repairSummary) root(root string) *repairCounts {
	if s[root] == nil {
		s[root] = &repairCounts{ClosedByReason: map[string]int{}, PreservedByReason: map[string]int{}, TerminalStatuses: map[string]int{}, Samples: map[string][]string{}, Truncated: map[string]int{}}
	}
	return s[root]
}
func (s repairSummary) finish() {
	for _, counts := range s {
		for reason, ids := range counts.Samples {
			slices.Sort(ids)
			if len(ids) > 10 {
				counts.Truncated[reason] = len(ids) - 10
				ids = ids[:10]
			}
			counts.Samples[reason] = ids
		}
	}
}
func repairTimestamp(raw string) (time.Time, error) {
	if parsed, err := timefmt.Parse(raw); err == nil {
		return parsed, nil
	}
	return time.Parse("2006-01-02 15:04:05", raw)
}
func repairPayloadSession(raw []byte) string {
	var envelope struct {
		TaskSpec json.RawMessage `json:"task_spec"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return ""
	}
	if len(envelope.TaskSpec) > 0 {
		raw = envelope.TaskSpec
	}
	var spec struct {
		Context struct {
			Extra map[string]json.RawMessage `json:"extra"`
		} `json:"context"`
	}
	if json.Unmarshal(raw, &spec) != nil {
		return ""
	}
	var id string
	if json.Unmarshal(spec.Context.Extra["work_session_id"], &id) != nil {
		return ""
	}
	return id
}
func readRepairSessions(ctx context.Context, tx *sql.Tx) (result []repairSession, err error) {
	// Older migrations run before the ownership table exists. Inspect its
	// presence rather than teaching historical SQL about a future schema.
	var reservationTable int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_session_reservations'`).Scan(&reservationTable); err != nil {
		return nil, err
	}
	protected := "0"
	if reservationTable != 0 {
		protected = "EXISTS(SELECT 1 FROM dispatch_session_reservations r WHERE r.session_id=w.id AND r.state IN ('reserved','bound'))"
	}
	rows, err := tx.QueryContext(ctx, `SELECT w.id,w.task_id,w.repo_root,w.execution_source,w.metadata_json,w.started_at,w.updated_at,t.status,t.completed_at,`+protected+` FROM work_sessions w LEFT JOIN tasks t ON t.id=w.task_id WHERE w.status='active' ORDER BY w.id`)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
	}()
	for rows.Next() {
		var s repairSession
		var raw, started, updated string
		var status sql.NullString
		if err = rows.Scan(&s.id, &s.taskID, &s.root, &s.source, &raw, &started, &updated, &status, &s.completed, &s.dispatchReserved); err != nil {
			return nil, err
		}
		s.taskExists = status.Valid
		s.status = status.String
		if json.Unmarshal([]byte(raw), &s.metadata) != nil {
			s.invalid = "malformed_metadata"
		}
		if s.metadata == nil {
			s.metadata = map[string]string{}
		}
		var startErr, updateErr error
		s.started, startErr = repairTimestamp(started)
		s.updated, updateErr = repairTimestamp(updated)
		if s.invalid == "" && (startErr != nil || updateErr != nil) {
			s.invalid = "malformed_timestamp"
		}
		result = append(result, s)
	}
	return result, rows.Err()
}
func readRepairQueue(ctx context.Context, tx *sql.Tx) (result []repairQueue, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,task_id,project_root,status,task_spec,COALESCE(leased_by,''),lease_expires_at,terminal_at FROM task_queue`)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
	}()
	for rows.Next() {
		var q repairQueue
		var raw []byte
		if err = rows.Scan(&q.id, &q.taskID, &q.root, &q.status, &raw, &q.holder, &q.expiry, &q.terminal); err != nil {
			return nil, err
		}
		q.sessionID = repairPayloadSession(raw)
		result = append(result, q)
	}
	return result, rows.Err()
}

// repairQueueState measures authority in the stored root, not process liveness.
type repairQueueState struct{ nonterminal, live, unknown, otherRoot bool }

func observeRepairQueue(s repairSession, queue []repairQueue, now time.Time) repairQueueState {
	var state repairQueueState
	for _, q := range queue {
		if q.root != "" && q.root != s.root {
			state.otherRoot = true
			continue
		}
		if q.status == "pending" {
			state.nonterminal = true
		}
		if q.status == "leased" {
			state.nonterminal = true
			expiry, err := repairTimestamp(q.expiry.String)
			if !q.expiry.Valid || err != nil || q.holder == "" {
				state.unknown = true
			} else if expiry.After(now) {
				state.live = true
			}
		}
	}
	return state
}
func repairExclusion(s repairSession) string {
	if s.dispatchReserved {
		return "dispatch_reservation"
	}
	if s.taskID == "" {
		return "release_only"
	}
	if !managedRepairSource(s.source) {
		return "nonmanaged_source"
	}
	if !s.taskExists {
		return "missing_task"
	}
	return s.invalid
}
func repairCompletionReceipt(s repairSession) bool {
	if s.status != "completed" || !s.completed.Valid {
		return false
	}
	completed, err := repairTimestamp(s.completed.String)
	return err == nil && completed.After(s.started) && completed.After(s.updated)
}
func repairAttemptEvidence(s repairSession, queue []repairQueue) (string, string) {
	bindingID := s.metadata["lease_queue_row_id"]
	resolved, terminal, uncertain := false, false, false
	for _, q := range queue {
		if q.taskID != s.taskID || (q.root != "" && q.root != s.root) {
			continue
		}
		explicit := q.sessionID == s.id
		bound := bindingID != "" && bindingID == q.id && (q.root == s.root || (q.root == "" && explicit))
		if !bound && !explicit {
			continue
		}
		if bound {
			resolved = true
		}
		if q.status == "pending" || q.status == "leased" {
			return "", ""
		}
		if (q.status == "completed" || q.status == "failed") && (bound || bindingID == "") {
			receipt, err := repairTimestamp(q.terminal.String)
			if q.terminal.Valid && err == nil && receipt.After(s.started) && receipt.After(s.updated) {
				terminal = true
			} else {
				uncertain = true
			}
		}
	}
	if bindingID != "" && !resolved {
		return "", "current_binding_unresolved"
	}
	if terminal {
		return "terminal_reference", ""
	}
	if repairCompletionReceipt(s) {
		return "completion_receipt", ""
	}
	if uncertain {
		return "", "terminal_time_unknown"
	}
	return "", ""
}
func repairDisposition(s repairSession, all []repairSession, queue []repairQueue, state repairQueueState) (status, reason, evidence string) {
	if exclusion := repairExclusion(s); exclusion != "" {
		return "", exclusion, ""
	}
	for _, next := range all {
		if repairExclusion(next) == "" && next.id != s.id && next.root == s.root && next.source == "daemon.redispatch" && (next.started.After(s.started) || next.metadata["previous_work_session_id"] == s.id) {
			if s.metadata["lease_execution_id"] != "" {
				return "revoked", "superseded", "superseded"
			}
			return "abandoned", "superseded", "superseded"
		}
	}
	proof, preserve := repairAttemptEvidence(s, queue)
	if preserve == "current_binding_unresolved" {
		return "", preserve, ""
	}
	if proof != "" {
		switch s.status {
		case "completed", "blocked", "escalated":
			return "ended", "task_" + s.status, proof
		case "cancelled":
			return "cancelled", "task_cancelled", proof
		}
	}
	if s.root == "" || state.otherRoot {
		return "", "root_or_backend_unknown", ""
	}
	if preserve != "" {
		return "", preserve, ""
	}
	if state.live {
		return "", "live_lease", ""
	}
	if state.unknown {
		return "", "lease_state_unknown", ""
	}
	if state.nonterminal {
		return "", "nonterminal_queue", ""
	}
	switch s.status {
	case "completed", "blocked", "cancelled", "escalated":
		return "", "reservation_or_unlinked", ""
	}
	return "", "nonterminal_task", ""
}

// managedRepairSource freezes migration 54 eligibility. Keep this local instead
// of using the live model predicate, whose future changes must not alter repairs
// of historical stores.
func managedRepairSource(source string) bool {
	return source == "daemon.enqueue" || source == "daemon.worker" || source == "daemon.redispatch"
}
func repairLegacyDispatchSessions(tx *sql.Tx) (summary repairSummary, err error) {
	summary = repairSummary{}
	defer summary.finish()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err = tx.ExecContext(ctx, `UPDATE _weft_meta SET value=value WHERE key='schema_version'`); err != nil {
		return summary, err
	}
	sessions, err := readRepairSessions(ctx, tx)
	if err != nil {
		return summary, err
	}
	queue, err := readRepairQueue(ctx, tx)
	if err != nil {
		return summary, err
	}
	sessionsByTask := map[string][]repairSession{}
	queueByTask := map[string][]repairQueue{}
	for _, s := range sessions {
		sessionsByTask[s.taskID] = append(sessionsByTask[s.taskID], s)
	}
	for _, q := range queue {
		queueByTask[q.taskID] = append(queueByTask[q.taskID], q)
	}
	now := time.Now().UTC()
	timestamp := timefmt.Format(now)
	if len(sessions) == 0 {
		summary.root("")
	}
	for _, s := range sessions {
		if err = ctx.Err(); err != nil {
			return summary, err
		}
		counts := summary.root(s.root)
		counts.ActiveScanned++
		state := observeRepairQueue(s, queueByTask[s.taskID], now)
		if repairExclusion(s) != "" || s.root == "" || state.otherRoot {
			counts.QueueUnknown++
		} else {
			if !state.nonterminal {
				counts.QueueQuiescent++
			}
			if state.live {
				counts.LiveLease++
			}
		}
		status, reason, proof := repairDisposition(s, sessionsByTask[s.taskID], queueByTask[s.taskID], state)
		if status == "" {
			counts.PreservedTotal++
			counts.PreservedByReason[reason]++
			counts.Samples[reason] = append(counts.Samples[reason], s.id)
			continue
		}
		s.metadata["terminal_reason"] = reason
		raw, marshalErr := json.Marshal(s.metadata)
		if marshalErr != nil {
			return summary, marshalErr
		}
		result, writeErr := tx.ExecContext(ctx, `UPDATE work_sessions SET status=?,ended_at=?,updated_at=?,metadata_json=? WHERE id=? AND status='active'`, status, timestamp, timestamp, string(raw), s.id)
		if writeErr != nil {
			return summary, fmt.Errorf("repair legacy dispatch session %s: %w", s.id, writeErr)
		}
		affected, countErr := result.RowsAffected()
		if countErr != nil {
			return summary, countErr
		}
		if affected != 1 {
			return summary, fmt.Errorf("repair session %s affected %d rows", s.id, affected)
		}
		counts.ClosedApplied++
		counts.ClosedByReason[proof]++
		counts.TerminalStatuses[status]++
	}
	return summary, ctx.Err()
}
