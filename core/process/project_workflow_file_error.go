package process

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ProjectWorkflowFileError reports an active project workflow file
// (.weft/process.yaml or .weft/workflows/default.yaml) that exists but cannot
// be read, parsed or validated. Callers use it to tell a broken file apart
// from an absent one; its Error text is the loader's established message.
type ProjectWorkflowFileError struct {
	// Path is the file that failed.
	Path string
	// Line is the 1-based source line the YAML decoder reported, or 0 when the
	// failure has no source line (an unreadable file or a structural rule).
	Line int
	// Problem is the failure without its file location.
	Problem string
	// Err is the underlying cause.
	Err error
}

func (e *ProjectWorkflowFileError) Error() string {
	return fmt.Sprintf("load process %q: %v", e.Path, e.Err)
}

func (e *ProjectWorkflowFileError) Unwrap() error { return e.Err }

// yamlLinePrefix matches the location yaml.v3 puts in front of a syntax
// error ("yaml: line 3: ...") and of each decode error ("line 3: ...").
var yamlLinePrefix = regexp.MustCompile(`^(?:yaml: )?line (\d+): `)

func newProjectWorkflowFileError(path string, cause error) *ProjectWorkflowFileError {
	e := &ProjectWorkflowFileError{Path: path, Problem: cause.Error(), Err: cause}
	var message string
	var syntax *YAMLSyntaxError
	var decode *yaml.TypeError
	switch {
	case errors.As(cause, &syntax):
		message = syntax.Err.Error()
	case errors.As(cause, &decode) && len(decode.Errors) > 0:
		// Report the first decode error; the rest stay in Err.
		message = strings.TrimSpace(decode.Errors[0])
	default:
		return e
	}
	if match := yamlLinePrefix.FindStringSubmatch(message); match != nil {
		if line, err := strconv.Atoi(match[1]); err == nil {
			e.Line = line
			e.Problem = message[len(match[0]):]
		}
	}
	return e
}
