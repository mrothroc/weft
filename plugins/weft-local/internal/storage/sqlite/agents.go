package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Shared query functions for agents that work with both *sql.DB and *sql.Tx
// via the querier interface.

// scanAgent scans an agent row from either *sql.Row or *sql.Rows.
func scanAgent(s scanner) (model.Agent, error) {
	var a model.Agent
	var lastSeen, createdAt string

	err := s.Scan(&a.ID, &a.Name, &lastSeen, &a.TasksCompleted, &createdAt)
	if err != nil {
		return model.Agent{}, err
	}

	a.LastSeen, err = time.Parse(time.RFC3339Nano, lastSeen)
	if err != nil {
		return model.Agent{}, fmt.Errorf("parsing last_seen: %w", err)
	}
	a.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Agent{}, fmt.Errorf("parsing created_at: %w", err)
	}

	return a, nil
}

// getOrCreateAgent retrieves an agent by name, creating one if it doesn't exist.
// This is the primary entry point for agent identity -- no registration required.
// Uses a single UPSERT statement to avoid the SELECT+INSERT race condition.
func getOrCreateAgent(ctx context.Context, q querier, name string) (*model.Agent, error) {
	if name == "" {
		return nil, fmt.Errorf("agent name: %w", model.ErrInvalid)
	}

	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("generating agent ID: %w", err)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO agents (id, name, last_seen, tasks_completed, created_at)
		 VALUES (?, ?, ?, 0, ?)
		 ON CONFLICT(name) DO UPDATE SET last_seen = excluded.last_seen`,
		id, name, now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("upserting agent %s: %w", name, err)
	}

	return getAgent(ctx, q, name)
}

// getAgent retrieves an agent by name.
// Returns model.ErrNotFound if no agent exists with the given name.
func getAgent(ctx context.Context, q querier, name string) (*model.Agent, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, name, last_seen, tasks_completed, created_at FROM agents WHERE name = ?`,
		name,
	)

	a, err := scanAgent(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("agent %s: %w", name, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting agent %s: %w", name, err)
	}

	return &a, nil
}

// getAgentByID retrieves an agent by ID.
// Returns model.ErrNotFound if no agent exists with the given ID.
func getAgentByID(ctx context.Context, q querier, id string) (*model.Agent, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, name, last_seen, tasks_completed, created_at FROM agents WHERE id = ?`,
		id,
	)

	a, err := scanAgent(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("agent with id %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting agent by id %s: %w", id, err)
	}

	return &a, nil
}

// updateAgentLastSeen updates the last_seen timestamp for the given agent.
func updateAgentLastSeen(ctx context.Context, q querier, name string) error {
	now := formatTime(time.Now())

	result, err := q.ExecContext(ctx,
		`UPDATE agents SET last_seen = ? WHERE name = ?`,
		now, name,
	)
	if err != nil {
		return fmt.Errorf("updating last_seen for agent %s: %w", name, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for agent %s", name),
		fmt.Errorf("agent %s: %w", name, model.ErrNotFound),
	); err != nil {
		return err
	}

	return nil
}

// incrementAgentTasksCompleted increments the tasks_completed count for an agent.
func incrementAgentTasksCompleted(ctx context.Context, q querier, name string) error {
	result, err := q.ExecContext(ctx,
		`UPDATE agents SET tasks_completed = tasks_completed + 1 WHERE name = ?`,
		name,
	)
	if err != nil {
		return fmt.Errorf("incrementing tasks_completed for agent %s: %w", name, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for agent %s", name),
		fmt.Errorf("agent %s: %w", name, model.ErrNotFound),
	); err != nil {
		return err
	}

	return nil
}

// listAgents returns all agents ordered by last_seen descending.
func listAgents(ctx context.Context, q querier) ([]model.Agent, error) {
	// This whole-result read needs a stable total order, not chronological tie
	// ordering: no caller performs latest-wins selection, and id matches the
	// package convention.
	rows, err := q.QueryContext(ctx,
		`SELECT id, name, last_seen, tasks_completed, created_at FROM agents ORDER BY last_seen DESC, id DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("listing agents: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var agents []model.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning agent: %w", err)
		}
		agents = append(agents, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating agent rows: %w", err)
	}

	// Return empty slice instead of nil for consistent JSON serialization.
	if agents == nil {
		agents = []model.Agent{}
	}

	return agents, nil
}

func (s *SQLiteStore) GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error) {
	agent, err := getOrCreateAgent(ctx, s.db, name)
	if err != nil {
		return nil, err
	}
	s.maybeExport("agents", agent.ID, agent)
	return agent, nil
}

func (s *SQLiteStore) UpdateAgentLastSeen(ctx context.Context, name string) error {
	if err := updateAgentLastSeen(ctx, s.db, name); err != nil {
		return err
	}
	agent, err := getAgent(ctx, s.db, name)
	if err == nil {
		s.maybeExport("agents", agent.ID, agent)
	}
	return nil
}

func (s *SQLiteStore) IncrementAgentTasksCompleted(ctx context.Context, name string) error {
	if err := incrementAgentTasksCompleted(ctx, s.db, name); err != nil {
		return err
	}
	agent, err := getAgent(ctx, s.db, name)
	if err == nil {
		s.maybeExport("agents", agent.ID, agent)
	}
	return nil
}

func (s *SQLiteStore) GetAgent(ctx context.Context, name string) (*model.Agent, error) {
	return getAgent(ctx, s.db, name)
}

func (s *SQLiteStore) GetAgentByID(ctx context.Context, id string) (*model.Agent, error) {
	return getAgentByID(ctx, s.db, id)
}

func (s *SQLiteStore) ListAgents(ctx context.Context) ([]model.Agent, error) {
	return listAgents(ctx, s.db)
}

func (t *txStore) GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error) {
	agent, err := getOrCreateAgent(ctx, t.tx, name)
	if err != nil {
		return nil, err
	}
	t.maybeExport("agents", agent.ID, agent)
	return agent, nil
}

func (t *txStore) UpdateAgentLastSeen(ctx context.Context, name string) error {
	if err := updateAgentLastSeen(ctx, t.tx, name); err != nil {
		return err
	}
	agent, err := getAgent(ctx, t.tx, name)
	if err == nil {
		t.maybeExport("agents", agent.ID, agent)
	}
	return nil
}

func (t *txStore) IncrementAgentTasksCompleted(ctx context.Context, name string) error {
	if err := incrementAgentTasksCompleted(ctx, t.tx, name); err != nil {
		return err
	}
	agent, err := getAgent(ctx, t.tx, name)
	if err == nil {
		t.maybeExport("agents", agent.ID, agent)
	}
	return nil
}

func (t *txStore) GetAgent(ctx context.Context, name string) (*model.Agent, error) {
	return getAgent(ctx, t.tx, name)
}

func (t *txStore) GetAgentByID(ctx context.Context, id string) (*model.Agent, error) {
	return getAgentByID(ctx, t.tx, id)
}

func (t *txStore) ListAgents(ctx context.Context) ([]model.Agent, error) {
	return listAgents(ctx, t.tx)
}
