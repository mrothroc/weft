package plugin

import (
	"bytes"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// validateOriginalErrorResponse is neutral ingress validation, not an error-code
// policy decision. Never expose jsonstrict errors: their key paths are untrusted.
func validateOriginalErrorResponse(raw []byte, requestID string) bool {
	var response transport.Response
	if jsonstrict.Decode(raw, &response,
		jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes),
		jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)) != nil {
		return false
	}
	if response.Type != transport.TypeResponse || requestID == "" || response.RequestID != requestID || response.Error == nil {
		return false
	}
	err := response.Error
	if strings.TrimSpace(err.Code) == "" || strings.TrimSpace(err.Message) == "" || err.Details == nil {
		return false
	}
	result := bytes.TrimSpace(response.Result)
	return len(result) == 0 || bytes.Equal(result, []byte("null"))
}
