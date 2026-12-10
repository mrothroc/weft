// Command gen-dispatch-doc-region renders the host's dispatch reference.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func main() {
	generate := render
	if len(os.Args) == 2 && os.Args[1] == "adhoc-troubleshooting" {
		generate = renderAdhocTroubleshooting
	} else if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: gen-dispatch-doc-region [adhoc-troubleshooting]")
		os.Exit(2)
	}
	if err := generate(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func render(w io.Writer) error {
	tool, action, parameters, err := mcp.DaemonEnqueueSchema()
	if err != nil {
		return err
	}
	synopsis, flags := cli.TasksDispatchReference()
	var body strings.Builder
	fmt.Fprintf(&body, "CLI command\n\n```text\n%s\n```\n\nSupply the task argument or a prompt.\n\n", synopsis)
	body.WriteString("| CLI flag | Type | Default | Purpose |\n| --- | --- | --- | --- |\n")
	for _, flag := range flags {
		fmt.Fprintf(&body, "| `--%s` | %s | %s | %s |\n", flag.Name, flag.Type, defaultCell(flag.Default), tableText(flag.Usage))
	}
	fmt.Fprintf(&body, "\nMCP tool call\n\n```json\n{\"name\": %q, \"arguments\": {\"action\": %q}}\n```\n\n", tool, action)
	body.WriteString("Use `task_id` for a task or `prompt` for a taskless ad hoc request or a pool prompt.\n\n")
	body.WriteString("| MCP parameter | Type | Values | Default |\n| --- | --- | --- | --- |\n")
	for _, parameter := range parameters {
		values := "—"
		if len(parameter.Values) != 0 {
			values = "`" + strings.Join(parameter.Values, "`, `") + "`"
		}
		fmt.Fprintf(&body, "| `%s` | %s | %s | %s |\n", parameter.Name, parameter.Type, values, defaultCell(parameter.Default))
	}
	body.WriteString(`
Stored tasks require a resolved workflow in both placements. Supply a workflow
name or configure the project's active workflow file or process name. Dispatch
refuses with dispatch_workflow_required when none resolves. Force reaches
stored-task prerequisite policy after workflow resolution. Taskless ad hoc
prompts keep their automatic-selection override.

Pool placement returns queue acceptance. A pool prompt without a task needs a
project. Ad hoc placement waits for a terminal outcome from a separate
per-lease workspace. An ad hoc prompt without a task ID creates no task.
For an MCP ad hoc call, the source root must match the session project.
MCP also accepts a task ID with a prompt for callers using that existing
task-backed request shape.`)
	body.WriteString("\n\nBoth placements use the executing host's named executor environment profile. Set `env_allowlist` in the daemon configuration to replace the adapter's inherited defaults.")
	_, err = io.WriteString(w, body.String()+"\n")
	return err
}

func defaultCell(value string) string {
	if value == "" {
		return "—"
	}
	return "`" + tableText(value) + "`"
}

func tableText(value string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ").Replace(value)
}

func renderAdhocTroubleshooting(w io.Writer) error {
	var body strings.Builder
	body.WriteString("| Reason code | Cause | Next step |\n| --- | --- | --- |\n")
	for _, row := range dispatch.AdhocRefusalGuidance() {
		fmt.Fprintf(&body, "| `%s` | %s | %s |\n", row.Kind, tableText(row.Cause), tableText(row.NextStep))
	}
	_, err := io.WriteString(w, body.String())
	return err
}
