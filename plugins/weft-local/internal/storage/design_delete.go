package storage

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// DesignDeleteRefusedError reports an active acquisition reference that keeps a
// design from being deleted. The caller must release the acquisition first.
type DesignDeleteRefusedError struct {
	DesignID           string
	TaskID             string
	ReplacementBinding string
	TaskGuardBinding   string
}

func (e *DesignDeleteRefusedError) Error() string {
	references := make([]string, 0, 2)
	if e.ReplacementBinding != "" {
		references = append(references, fmt.Sprintf("active replacement binding %q", e.ReplacementBinding))
	}
	if e.TaskGuardBinding != "" {
		references = append(references, fmt.Sprintf("active task guard %q", e.TaskGuardBinding))
	}
	if len(references) == 0 {
		references = append(references, "an active acquisition")
	}
	return fmt.Sprintf("design %s on task %s cannot be deleted: referenced by %s; release the acquisition before deleting", e.DesignID, e.TaskID, strings.Join(references, " and "))
}

func (e *DesignDeleteRefusedError) Unwrap() error { return model.ErrConflict }
