package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions"
)

type docRegionsParams struct {
	Action           string `json:"action"`
	IncludeUntracked bool   `json:"include_untracked,omitempty"`
	Paranoid         bool   `json:"paranoid,omitempty"`
	Output           string `json:"output,omitempty"`
}

func (p *Plugin) registerDocRegionsHandlers() {
	register := func(action string, run func(context.Context, string, docregions.Options) docregions.Report) {
		registerHandler(p, "doc-regions", action, "doc region", func(ctx context.Context, req docRegionsParams) (HandlerResult, error) {
			if strings.TrimSpace(p.projectRoot) == "" {
				return HandlerResult{}, invalidParams("doc-regions requires a project root")
			}
			format := req.Output
			if format == "" {
				format = "json"
			}
			if format != "json" && format != "jsonl" {
				return HandlerResult{}, invalidParams("output must be json or jsonl")
			}
			if action != "verify" && format == "jsonl" {
				return HandlerResult{}, invalidParams("jsonl output is supported only by doc-regions verify")
			}
			report := run(ctx, p.projectRoot, docregions.Options{
				IncludeUntracked: req.IncludeUntracked,
				Paranoid:         req.Paranoid,
			})
			stdout, stderr, err := renderDocRegionsReport(report, format)
			if err != nil {
				return HandlerResult{}, err
			}
			control := coreplugin.CLIControl{Stdout: stdout, Stderr: stderr, ExitCode: report.ExitCode}
			if report.ExitCode != docregions.ExitCurrent {
				control.Error = fmt.Sprintf("doc-regions %s reported %d finding(s)", action, len(report.Findings))
			}
			return result(coreplugin.CLIControlEnvelope{CLI: &control}), nil
		})
	}
	register("list", docregions.List)
	register("verify", docregions.Verify)
	register("sync", docregions.Sync)
}

func renderDocRegionsReport(report docregions.Report, format string) (string, string, error) {
	if format == "jsonl" {
		var output strings.Builder
		for _, finding := range report.Findings {
			line, err := json.Marshal(finding)
			if err != nil {
				return "", "", fmt.Errorf("marshal doc-regions finding: %w", err)
			}
			output.Write(line)
			output.WriteByte('\n')
		}
		return output.String(), docregions.Limitation + "\n", nil
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", "", fmt.Errorf("marshal doc-regions report: %w", err)
	}
	return string(data) + "\n", "", nil
}
