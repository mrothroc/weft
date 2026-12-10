package mcp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// JsonResult marshals v to JSON and returns it as a successful CallToolResult.
func JsonResult(v any) (*gomcp.CallToolResult, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshalling result: %w", err)
	}
	return gomcp.NewToolResultText(string(data)), nil
}

// SanitizeError passes the error through to the MCP caller with a correlation
// ref ID for server-side log matching. The full error message is preserved
// because MCP callers are AI agents running locally — they need the actual
// error to take corrective action (retry, authenticate, escalate).
//
// Error sanitization is the responsibility of remote services (BFF, data-service,
// etc.) at their HTTP boundary. By the time an error reaches this function,
// sensitive details (SQL, internal paths, stack traces) should already have
// been stripped by the server. Do NOT re-introduce sanitization here — hiding
// errors from the local agent causes it to retry blindly instead of recovering.
func SanitizeError(toolName string, err error) (*gomcp.CallToolResult, error) {
	refID := generateRefID()
	log.Printf("[%s] error (ref: %s): %v", toolName, refID, err)
	return gomcp.NewToolResultError(fmt.Sprintf("%v (ref: %s)", err, refID)), nil
}

// generateRefID returns an 8-character hex string for error correlation.
func generateRefID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b)
}
