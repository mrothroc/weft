package executor

import (
	"fmt"
	"sort"
	"strings"
)

// ReservedExtraKeyPrefix marks neutral signal keys that host components own and
// inject into Quest.Context.Extra (e.g. "weft.complexity_signal"). These are
// consumed programmatically by the host (scheduler routing, etc.) and must
// NEVER be rendered into an executor prompt — they are machine signals, not
// human-facing context. All prompt builders skip keys carrying this prefix.
const ReservedExtraKeyPrefix = "weft."

// IsReservedExtraKey reports whether an Extra key is a reserved neutral signal
// that prompt builders must not render. It covers weft.complexity_signal and
// any future weft.* signal keys.
func IsReservedExtraKey(key string) bool {
	return strings.HasPrefix(key, ReservedExtraKeyPrefix)
}

// RenderableExtra returns the human-facing Quest.Context.Extra values that
// belong in an executor prompt, in deterministic (key-sorted) order. It is the
// single shared decision point used by every adapter (claude template, codex +
// opencode via cliexec) so the three never drift on which entries render or how.
//
// Rendering rules, in order of precedence:
//   - Reserved weft.* keys are skipped entirely (machine signals, not prompt text).
//   - Values implementing fmt.Stringer render via String().
//   - Strings render as-is.
//   - Any other type renders via "%v" — never silently dropped.
//
// Ordering is by key so the same Extra map produces an equivalent prompt across
// adapters (modulo each adapter's own surrounding markdown/ordering).
func RenderableExtra(extra map[string]any) []string {
	if len(extra) == 0 {
		return nil
	}

	keys := make([]string, 0, len(extra))
	for k := range extra {
		if IsReservedExtraKey(k) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rendered := make([]string, 0, len(keys))
	for _, k := range keys {
		rendered = append(rendered, renderExtraValue(extra[k]))
	}
	return rendered
}

// renderExtraValue renders a single Extra value to its prompt string form,
// preferring fmt.Stringer, then a raw string, then a "%v" fallback so no typed
// plugin value is silently dropped.
func renderExtraValue(v any) string {
	switch tv := v.(type) {
	case fmt.Stringer:
		return tv.String()
	case string:
		return tv
	default:
		return fmt.Sprintf("%v", tv)
	}
}
