package storage

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"time"
	"wefthq.dev/weft/core/executor"
)

// FreezeEscalationIntent is shared by scheduler and worker producers. The
// caller supplies its immutable effect identity; no mutable event map escapes.
func FreezeEscalationIntent(task, root, pause string, evt executor.EscalationEvent, at time.Time) (executor.EscalationEvent, *PendingEscalation, error) {
	if task == "" || evt.TaskID != "" && evt.TaskID != task {
		return evt, nil, errors.New("escalation event must identify its lease task")
	}
	if !filepath.IsAbs(root) || pause == "" {
		return evt, nil, errors.New("escalation intent requires an absolute root and effect identity")
	}
	metadata := make(map[string]string, len(evt.Metadata)+1)
	for k, v := range evt.Metadata {
		metadata[k] = v
	}
	metadata[EscalationPauseIDKey] = pause
	evt.Metadata = metadata
	evt.Options = append([]string(nil), evt.Options...)
	evt.TaskID = task
	raw, err := json.Marshal(evt)
	if err != nil {
		return evt, nil, err
	}
	return evt, &PendingEscalation{PauseID: pause, TaskID: task, ProjectRoot: root, PayloadVersion: 1, EventJSON: raw, CreatedAt: at}, nil
}
