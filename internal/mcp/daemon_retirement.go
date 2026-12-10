package mcp

import "strings"

// These actions remain in daemonActions during the typed-refusal transition.
var daemonObservationRetirements = map[string]string{
	"workers":         "daemon action=workers is retired. Use worker action=list view=execution for the worker inventory and configured executors.",
	"worker_liveness": "daemon action=worker_liveness is retired. Use worker action=liveness.",
	"status":          "daemon action=status is retired. For task status, use tasks action=get or weft tasks watch <task-id> with a remote daemon provider. Use --snapshot for a single execution status report. For the executor registry, use worker action=list view=registry.",
}

func daemonObservationRetirementHelp() string {
	var help strings.Builder
	for _, action := range daemonActions {
		if message := daemonObservationRetirements[action]; message != "" {
			help.WriteByte(' ')
			help.WriteString(message)
		}
	}
	return help.String()
}
