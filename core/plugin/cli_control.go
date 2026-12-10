package plugin

import "encoding/json"

// CLIControl is an opt-in plugin result that carries rendered command streams
// and a process exit code. CLI and MCP hosts both decode this shape so a plugin
// cannot appear successful on one surface after reporting failure on another.
type CLIControl struct {
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

// CLIControlEnvelope reserves _weft_cli for CLI-aware plugin results.
type CLIControlEnvelope struct {
	CLI *CLIControl `json:"_weft_cli"`
}

// DecodeCLIControl recognizes the reserved control envelope. Non-control
// plugin results, including malformed JSON, are left to the caller unchanged.
func DecodeCLIControl(result json.RawMessage) (CLIControl, bool) {
	var envelope CLIControlEnvelope
	if err := json.Unmarshal(result, &envelope); err != nil || envelope.CLI == nil {
		return CLIControl{}, false
	}
	return *envelope.CLI, true
}
