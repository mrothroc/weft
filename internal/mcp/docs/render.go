package docs

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

// Surface identifies the reader; registration always retains canonical source.
type Surface string

const (
	MCP Surface = "mcp"
	CLI Surface = "cli"
)

var invocationName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
var shellLiteral = regexp.MustCompile(`^[a-zA-Z0-9_./:@,+-]+$`)

// Render expands invocation markup after source resolution (including live
// sources and overrides). Malformed markup is an error, never a raw-body fallback.
// invoke takes tool, action, then pairs of parameter name and MCP value literal.
func Render(topic, source string, surface Surface) (string, error) {
	if surface != MCP && surface != CLI {
		return "", fmt.Errorf("topic %s: unknown surface %q", topic, surface)
	}
	tmpl, err := template.New(topic).Funcs(template.FuncMap{"invoke": func(tool, action string, params ...string) (string, error) {
		return renderInvocation(surface, tool, action, params)
	}}).Option("missingkey=error").Parse(source)
	if err != nil {
		return "", fmt.Errorf("topic %s: %w", topic, err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, nil); err != nil {
		return "", fmt.Errorf("topic %s (%s): %w", topic, surface, err)
	}
	return out.String(), nil
}

func renderInvocation(surface Surface, tool, action string, params []string) (string, error) {
	if !invocationName.MatchString(tool) || !invocationName.MatchString(action) || len(params)%2 != 0 {
		return "", fmt.Errorf("invoke requires tool, action, and name/value pairs")
	}
	result := tool + " action=" + action
	if surface == CLI {
		result = "weft " + tool + " " + action
	}
	for i := 0; i < len(params); i += 2 {
		key, value := params[i], params[i+1]
		if !invocationName.MatchString(key) || value == "" {
			return "", fmt.Errorf("invalid invocation parameter %q", key)
		}
		if surface == MCP {
			result += " " + key + "=" + value
			continue
		}
		decoded := value
		if strings.HasPrefix(value, `"`) {
			var err error
			decoded, err = strconv.Unquote(value)
			if err != nil {
				return "", fmt.Errorf("parameter %s: %w", key, err)
			}
		}
		flag := " --" + strings.ReplaceAll(key, "_", "-")
		if value == "true" || value == "false" {
			result += flag + "=" + value
			continue
		}
		result += flag + " " + quoteShell(decoded)
	}
	return result, nil
}

func quoteShell(value string) string {
	if shellLiteral.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// GetForSurface resolves the same source and owner precedence for every reader.
func GetForSurface(topic, overrideDir string, disabled map[string]struct{}, surface Surface) (string, bool, error) {
	r, ok, err := ResolveForSurface(topic, overrideDir, disabled, surface)
	return r.Content, ok, err
}
