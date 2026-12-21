package weftlocal

import (
	"context"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

func pendingDecisionSummary(ctx context.Context, svc service.HumanDecisions, filter storage.HumanDecisionFilter) (HandlerResult, error) {
	text, err := hd.PendingDecisionSummary(func(offset int) ([]hd.SummaryRequest, error) {
		filter.Offset = offset
		rows, err := svc.List(ctx, filter)
		if err != nil {
			return nil, err
		}
		page := make([]hd.SummaryRequest, len(rows))
		for i, r := range rows {
			page[i] = hd.SummaryRequest{RequestID: r.ID, ProjectID: r.ProjectID, SubjectKind: r.SubjectKind, RunID: r.RunID, TaskID: r.TaskID, Question: r.Question}
		}
		return page, nil
	})
	if err != nil {
		return HandlerResult{}, err
	}
	return result(coreplugin.CLIControlEnvelope{CLI: &coreplugin.CLIControl{Stdout: text}}), nil
}
