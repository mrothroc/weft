package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

// OutputMode controls how commands render their results.
type OutputMode string

const (
	OutputText OutputMode = "text" // default: caller uses tabwriter
	OutputJSON OutputMode = "json" // pure JSON on stdout
	OutputID   OutputMode = "id"   // one ID per line on stdout
)

// ErrTextNotHandled is returned by PrintList/PrintItem in text mode,
// signalling the caller to use its own tabwriter rendering.
var ErrTextNotHandled = errors.New("text mode: caller must handle output")

// IDer is an optional interface for types that expose an identifier.
// Types implementing this take precedence over reflection-based ID extraction.
type IDer interface {
	GetID() string
}

// RegisterOutputFlag adds --output/-o to a cobra command with allowed
// values "text", "json", and "id". Default is "text".
func RegisterOutputFlag(cmd *cobra.Command) {
	cmd.Flags().StringP("output", "o", "text", `output format: "text", "json", or "id"; plugin JSON passthrough contract: docs/architecture/cli-json-output.md`)
}

// registerReadJSONFlag adds the canonical selector to native reads that
// need only a JSON override of their default view.
func registerReadJSONFlag(cmd *cobra.Command) {
	format := cmd.Flags().String(plugin.ListOutputFormatFlag, "", "Output format (json)")
	previous := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed(plugin.ListOutputFormatFlag) && *format != string(OutputJSON) {
			return fmt.Errorf("--%s must be json, got %q", plugin.ListOutputFormatFlag, *format)
		}
		if previous != nil {
			return previous(cmd, args)
		}
		return nil
	}
}

// GetOutputMode gives the read selector priority over the legacy --output flag.
// Unrecognised legacy values fall back to OutputText.
func GetOutputMode(cmd *cobra.Command) OutputMode {
	if format, _ := cmd.Flags().GetString(plugin.ListOutputFormatFlag); format == string(OutputJSON) {
		return OutputJSON
	}
	v, _ := cmd.Flags().GetString("output")
	switch OutputMode(v) {
	case OutputJSON:
		return OutputJSON
	case OutputID:
		return OutputID
	default:
		return OutputText
	}
}

// Formatter handles output rendering with timing metadata.
// Use NewFormatter to create one, and always defer Done().
type Formatter struct {
	mode  OutputMode
	start time.Time
	// cmd supplies the output streams at write time, so cmd.SetOut and
	// cmd.SetErr are honoured and an unset command keeps the process streams.
	cmd *cobra.Command
}

// NewFormatter creates a Formatter that reads its mode from cmd's flags
// and records the current time for the elapsed-time footer.
func NewFormatter(cmd *cobra.Command) *Formatter {
	return &Formatter{
		mode:  GetOutputMode(cmd),
		start: time.Now(),
		cmd:   cmd,
	}
}

// IsText returns true when the formatter is in text mode. Callers use
// this to decide whether to fall through to their own tabwriter code.
func (f *Formatter) IsText() bool {
	return f.mode == OutputText
}

// PrintList renders a slice of items to the command's output.
//   - JSON mode: indented JSON array.
//   - ID mode: one ID per line (via IDer interface or "ID" struct field).
//   - Text mode: returns ErrTextNotHandled.
func (f *Formatter) PrintList(items any) error {
	switch f.mode {
	case OutputJSON:
		return writeJSON(f.cmd.OutOrStdout(), items)
	case OutputID:
		return writeIDs(f.cmd.OutOrStdout(), items)
	default:
		return ErrTextNotHandled
	}
}

// PrintItem renders a single item to the command's output.
//   - JSON mode: indented JSON object.
//   - ID mode: the item's ID on a single line.
//   - Text mode: returns ErrTextNotHandled.
func (f *Formatter) PrintItem(item any) error {
	switch f.mode {
	case OutputJSON:
		return writeJSON(f.cmd.OutOrStdout(), item)
	case OutputID:
		id, err := extractID(item)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f.cmd.OutOrStdout(), id)
		return err
	default:
		return ErrTextNotHandled
	}
}

// PrintID writes each id on its own line to the command's output.
// This works in any mode and is useful after create/update operations.
func (f *Formatter) PrintID(ids ...string) error {
	for _, id := range ids {
		if _, err := fmt.Fprintln(f.cmd.OutOrStdout(), id); err != nil {
			return err
		}
	}
	return nil
}

// Done writes an elapsed-time footer to the command's error output in json/id mode.
// In text mode it is a no-op. Always call via defer.
func (f *Formatter) Done() {
	if f.mode == OutputText {
		return
	}
	elapsed := time.Since(f.start).Milliseconds()
	_, _ = fmt.Fprintf(f.cmd.ErrOrStderr(), "[%dms]\n", elapsed)
}

// writeJSON marshals v as indented JSON and writes it to w.
func writeJSON(w io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal json: %w", err)
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

// writeIDs iterates over a slice and prints each element's ID.
func writeIDs(w io.Writer, slice any) error {
	rv := reflect.ValueOf(slice)
	if rv.Kind() != reflect.Slice {
		return fmt.Errorf("PrintList: expected slice, got %T", slice)
	}
	for i := 0; i < rv.Len(); i++ {
		elem := rv.Index(i).Interface()
		id, err := extractID(elem)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, id); err != nil {
			return err
		}
	}
	return nil
}

// extractID returns the ID of item. It first checks if item implements
// IDer, then falls back to looking for a struct field named "ID".
func extractID(item any) (string, error) {
	if ider, ok := item.(IDer); ok {
		return ider.GetID(), nil
	}

	rv := reflect.ValueOf(item)
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Struct {
		f := rv.FieldByName("ID")
		if f.IsValid() {
			return fmt.Sprintf("%v", f.Interface()), nil
		}
	}
	return "", fmt.Errorf("cannot extract ID from %T: no GetID() method and no ID field", item)
}
