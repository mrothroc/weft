package dispatch

import "wefthq.dev/weft/internal/procidentity"

// DetachedWarning is advisory and never part of the retained terminal record.
type DetachedWarning struct {
	Message   string                         `json:"message"`
	Processes []procidentity.DetachedProcess `json:"processes,omitempty"`
}
