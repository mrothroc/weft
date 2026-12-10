package pluginproxy

import (
	"encoding/json"
	"io"

	"wefthq.dev/weft/internal/plugin"
)

func renderOODAError(w io.Writer, code, message string, details map[string]any, identity plugin.ServingPluginIdentity) {
	env := plugin.ProtocolError{
		Code:    code,
		Message: message,
	}
	if len(details) > 0 {
		env.Details = details
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var output any = env
	if identity.ID != "" {
		output = struct {
			plugin.ProtocolError
			Meta map[string]plugin.ServingPluginIdentity `json:"_meta"`
		}{env, map[string]plugin.ServingPluginIdentity{"serving_plugin": identity}}
	}
	_ = enc.Encode(output)
}
