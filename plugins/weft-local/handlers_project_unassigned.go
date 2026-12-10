package weftlocal

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func (p *Plugin) registerUnassignedReportHandler() {
	type reportParams struct {
		Action string `json:"action"`
		DryRun bool   `json:"dry_run"`
		Limit  *int   `json:"limit,omitempty"`
		Offset int    `json:"offset,omitempty"`
	}
	registerHandler(p, "projects", "report_unassigned", "project", func(ctx context.Context, req reportParams) (HandlerResult, error) {
		limit := 200
		if req.Limit != nil {
			limit = *req.Limit
		}
		if limit < 1 || limit > 1000 || req.Offset < 0 {
			return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: "limit must be 1..1000; 'offset' must be nonnegative"}
		}
		reporter, ok := p.store.(storage.UnassignedReporter)
		if !ok {
			return HandlerResult{}, &ProtocolError{Code: "UNAVAILABLE", Message: "unassigned report requires the local SQLite store"}
		}
		report, err := reporter.ReportUnassigned(ctx, limit, req.Offset)
		if err != nil {
			return HandlerResult{}, err
		}
		report.DryRun = req.DryRun
		return result(report), nil
	})
}

func (l *lazyStore) ReportUnassigned(ctx context.Context, limit, offset int) (*storage.UnassignedReport, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	if storeinit.IsEmptyReadStore(s) {
		return storage.EmptyUnassignedReport(limit, offset), nil
	}
	reporter, ok := s.(storage.UnassignedReporter)
	if !ok {
		return nil, &ProtocolError{Code: "UNAVAILABLE", Message: "unassigned report requires the local SQLite store"}
	}
	return reporter.ReportUnassigned(ctx, limit, offset)
}
