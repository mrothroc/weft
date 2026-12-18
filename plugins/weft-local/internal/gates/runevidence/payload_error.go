package runevidence

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/core/jsonstrict"
)

// blockPayloadError reclassifies a strict-json refusal of the engine-authored
// no-change payload as malformed block evidence. The message names the
// <weft-no-change> block and the strict rule, path and byte offset, and omits
// the host/plugin "strict-json-v1 upgrade required" guidance. It does not
// unwrap to the jsonstrict error, so the pluginserver boundary reports
// malformed_evidence rather than a strict-json upgrade. Non-strict refusals
// pass through unchanged.
func blockPayloadError(err error) error {
	var strict *jsonstrict.Error
	if !errors.As(err, &strict) {
		return err
	}
	return &malformedBlockError{rule: strict.Rule, path: strict.Path, offset: strict.Offset}
}

type malformedBlockError struct {
	rule   string
	path   string
	offset int64
}

func (e *malformedBlockError) Error() string {
	return fmt.Sprintf("malformed <weft-no-change> block: payload refused by strict rule %q at %s (byte %d)", e.rule, e.path, e.offset)
}
