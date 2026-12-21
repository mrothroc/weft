package procidentity

import "time"

// DetachedProcess is a display-only observation. It conveys no ownership.
type DetachedProcess struct {
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"started_at"`
	Executable   string    `json:"executable"`
	CheckCommand string    `json:"check_command"`
}
