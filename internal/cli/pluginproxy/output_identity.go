package pluginproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// stampPluginJSON annotates a complete object and preserves other streams.
func stampPluginJSON(raw []byte, bt app.ActiveBundleTool) ([]byte, error) {
	if bt.ServingIdentity.ID == "" {
		return raw, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return raw, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return raw, nil
	}
	if _, exists := object["_meta"]; exists {
		return nil, commandFailed("PLUGIN_RESULT_META_COLLISION", fmt.Sprintf("plugin %q tool %q emitted reserved top-level _meta", bt.OwnerPlugin, bt.Name))
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]plugin.ServingPluginIdentity{"serving_plugin": bt.ServingIdentity}); err != nil {
		return nil, err
	}
	meta := bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	// Insert after the last member (or opening brace), retaining every payload
	// byte, including whitespace before the closing brace and stream framing.
	closing := len(bytes.TrimRight(raw, " \t\r\n")) - 1
	insertAt := len(bytes.TrimRight(raw[:closing], " \t\r\n"))
	result := append([]byte(nil), raw[:insertAt]...)
	if len(object) > 0 {
		result = append(result, ',')
	}
	result = append(result, `"_meta":`...)
	result = append(result, meta...)
	result = append(result, raw[insertAt:]...)
	return result, nil
}

const invalidPluginOutputCode = "INVALID_PLUGIN_OUTPUT"

// emitPluginStreams preflights both streams before writing the result.
func emitPluginStreams(stdoutRaw, stderrRaw []byte, bt app.ActiveBundleTool, view pluginOutputView, stdout, stderr io.Writer) error {
	var notice bytes.Buffer
	var outputErr error
	renderTable := false
	if (view == outputJSON || view == outputJSONPage) && !json.Valid(stdoutRaw) {
		message := "plugin stdout must contain exactly one JSON value"
		outputErr = commandFailed(invalidPluginOutputCode, message)
		renderOODAError(&notice, invalidPluginOutputCode, message, nil, bt.ServingIdentity)
		stdoutRaw = nil
	}
	if view == outputTable || view == outputJSONPage {
		rows, page := decodeListEnvelope(stdoutRaw)
		if view == outputTable {
			if rows == nil {
				notice.WriteString("Could not render the list response as a table, printing raw JSON.\n")
			} else {
				var table bytes.Buffer
				if err := renderItemsTable(rows, &table); err != nil {
					return err
				}
				stdoutRaw = table.Bytes()
				renderTable = true
			}
		}
		if view == outputJSONPage || rows != nil {
			if err := writeTruncationNotice(page, len(rows), &notice); err != nil {
				return err
			}
		}
	}
	if !renderTable && hasGuidanceCommands(stdoutRaw) {
		notice.WriteString(guidanceSyntaxNotice)
	}
	var err error
	if !renderTable {
		stdoutRaw, err = stampPluginJSON(stdoutRaw, bt)
		if err != nil {
			return reportOutputCollision(stderr, bt, err)
		}
	}
	stderrRaw, err = stampPluginJSON(stderrRaw, bt)
	if err != nil {
		return reportOutputCollision(stderr, bt, err)
	}
	if len(stdoutRaw) > 0 {
		if _, err = stdout.Write(stdoutRaw); err != nil {
			return err
		}
	}
	if _, err = stderr.Write(stderrRaw); err != nil {
		return err
	}
	if notice.Len() > 0 && len(stderrRaw) > 0 && stderrRaw[len(stderrRaw)-1] != '\n' {
		if _, err = io.WriteString(stderr, "\n"); err != nil {
			return err
		}
	}
	if _, err = stderr.Write(notice.Bytes()); err != nil {
		return err
	}
	return outputErr
}

// reportOutputCollision emits a routed output error before any colliding payload.
func reportOutputCollision(stderr io.Writer, bt app.ActiveBundleTool, err error) error {
	renderOODAError(stderr, "PLUGIN_RESULT_META_COLLISION", err.Error(), nil, bt.ServingIdentity)
	return err
}

// dispatchCLIControl implements a neutral plugin-to-CLI rendering envelope.
// It is intentionally opt-in via the reserved _weft_cli key. The envelope is
// unwrapped before rendering: complete object streams receive serving identity,
// while other stream shapes retain their existing bytes and exit policy.
func dispatchCLIControl(result json.RawMessage, bt app.ActiveBundleTool, view pluginOutputView, stdout, stderr io.Writer) (bool, error) {
	control, ok := coreplugin.DecodeCLIControl(result)
	if !ok {
		return false, nil
	}
	if view == outputTable && control.ExitCode != 0 {
		view = outputPassthrough
	}
	if err := emitPluginStreams([]byte(control.Stdout), []byte(control.Stderr), bt, view, stdout, stderr); err != nil {
		var failure commandError
		if control.ExitCode != 0 && errors.As(err, &failure) && failure.code == invalidPluginOutputCode {
			return true, commandFailedWithExit(failure.code, failure.message, control.ExitCode)
		}
		return true, err
	}
	if control.ExitCode == 0 {
		return true, nil
	}
	message := control.Error
	if message == "" {
		message = "plugin command reported failure"
	}
	return true, commandFailedWithExit("PLUGIN_EXIT", message, control.ExitCode)
}

// guidanceSyntaxNotice labels pattern guidance for CLI readers. Its
// required_actions are written in MCP tool syntax, shared with MCP clients.
const guidanceSyntaxNotice = "Note: pattern_guidance commands use MCP tool syntax (tool action=<action> key=value). " +
	"From the CLI, run them as weft <tool> <action> --<key> value with underscores in keys written as hyphens, " +
	"for example `tasks action=create project_id=X` is `weft tasks create --project-id X`; see weft <tool> <action> --help.\n"

// hasGuidanceCommands reports whether a complete JSON object payload carries
// pattern guidance with at least one required action.
func hasGuidanceCommands(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var payload struct {
		PatternGuidance *struct {
			RequiredActions []json.RawMessage `json:"required_actions"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return false
	}
	return payload.PatternGuidance != nil && len(payload.PatternGuidance.RequiredActions) > 0
}
