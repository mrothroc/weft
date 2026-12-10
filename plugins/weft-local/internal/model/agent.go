package model

import "time"

// Agent represents an agent identity. Agents are auto-created on first use --
// no registration required. Any name string works as an agent_id.
type Agent struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	LastSeen       time.Time `json:"last_seen"`
	TasksCompleted int       `json:"tasks_completed"`
	CreatedAt      time.Time `json:"created_at"`
}
