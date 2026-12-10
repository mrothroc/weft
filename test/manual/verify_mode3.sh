#!/usr/bin/env bash
# verify_mode3.sh -- Manual verification procedure for Mode 3 (ModeCloud) end-to-end.
#
# This script documents the steps to verify that browser-based authentication
# correctly upgrades weft to Mode 3 and that CRUD operations route through the BFF.
#
# Prerequisites:
#   - weft binary built: make build
#   - BFF service running at the URL below (or use the dev deployment)
#   - A browser available for OAuth login
#   - A valid Google account with tenant membership
#
# Usage:
#   ./test/manual/verify_mode3.sh
#
# This script is semi-automated: it starts weft and issues MCP commands, but
# the browser login step requires human interaction.

set -euo pipefail

# --- Configuration ---
WEFT_API_URL="${WEFT_API_URL:-https://bff.example.com}"
WEB_APP_URL="${WEB_APP_URL:-https://app.example.com}"
WEFT_BINARY="${WEFT_BINARY:-./weft}"
SESSION_FILE="$HOME/.weft/session.json"

echo "=== Mode 3 End-to-End Verification ==="
echo ""
echo "Configuration:"
echo "  WEFT_API_URL:     $WEFT_API_URL"
echo "  WEB_APP_URL: $WEB_APP_URL"
echo "  WEFT_BINARY: $WEFT_BINARY"
echo "  SESSION:     $SESSION_FILE"
echo ""

# --- Step 0: Clean state ---
echo "--- Step 0: Clean state ---"
if [ -f "$SESSION_FILE" ]; then
    echo "Removing existing session file..."
    rm -f "$SESSION_FILE"
fi
echo "PASS: Clean state confirmed (no session file)"
echo ""

# --- Step 1: Verify weft binary exists ---
echo "--- Step 1: Verify weft binary ---"
if [ ! -x "$WEFT_BINARY" ]; then
    echo "FAIL: weft binary not found at $WEFT_BINARY"
    echo "  Run: make build"
    exit 1
fi
echo "PASS: weft binary found at $WEFT_BINARY"
echo ""

# --- Step 2: Verify Mode 1 (no auth) ---
echo "--- Step 2: Verify Mode 1 (unauthenticated) ---"
echo "Call: auth action=status"
echo ""
echo "Expected output:"
echo '  {"logged_in": false}'
echo ""
echo "Verify that the mode is ModeLocal (1) in stderr logs."
echo ""
echo "MCP command (paste into MCP client):"
echo '  {"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"auth","arguments":{"action":"status"}}}'
echo ""
read -p "Press Enter after verifying Mode 1 status... "
echo ""

# --- Step 3: Browser login ---
echo "--- Step 3: Browser login (interactive) ---"
echo "Start weft with WEFT_API_URL to enable Mode 3:"
echo ""
echo "  WEFT_API_URL=$WEFT_API_URL WEB_APP_URL=$WEB_APP_URL $WEFT_BINARY mcp"
echo ""
echo "Then call auth action=login via MCP:"
echo '  {"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"auth","arguments":{"action":"login"}}}'
echo ""
echo "Expected behavior:"
echo "  1. Browser opens to $WEB_APP_URL/login?redirect_uri=http://127.0.0.1:<port>/callback&state=<state>&code_challenge=<challenge>&code_challenge_method=S256"
echo "  2. User authenticates with Google"
echo "  3. Redirect back to 127.0.0.1 callback server"
echo "  4. Code exchanged for tokens via BFF POST /auth/code-exchange"
echo "  5. Session saved to $SESSION_FILE"
echo ""
echo "Expected MCP response:"
echo '  {"logged_in": true, "email": "<user_email>", "user_id": "<firebase_uid>", "tenant_id": "<tenant_id>", "mode": "cloud"}'
echo ""
read -p "Press Enter after browser login completes successfully... "
echo ""

# --- Step 4: Verify session file ---
echo "--- Step 4: Verify session persistence ---"
if [ -f "$SESSION_FILE" ]; then
    echo "PASS: Session file exists at $SESSION_FILE"
    echo "Contents (redacted tokens):"
    if command -v jq &> /dev/null; then
        jq '{user_id, email, tenant_id, expires_at, has_id_token: (.id_token | length > 0), has_refresh_token: (.refresh_token | length > 0)}' "$SESSION_FILE"
    else
        echo "  (install jq for pretty output)"
        ls -la "$SESSION_FILE"
    fi
else
    echo "FAIL: Session file not found at $SESSION_FILE"
    echo "  Login may have failed. Check stderr output."
fi
echo ""
read -p "Press Enter to continue... "
echo ""

# --- Step 5: Verify Mode 3 (cloud) ---
echo "--- Step 5: Verify mode upgraded to ModeCloud (3) ---"
echo "Call: auth action=status"
echo ""
echo "MCP command:"
echo '  {"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"auth","arguments":{"action":"status"}}}'
echo ""
echo "Expected output:"
echo '  {"logged_in": true, "email": "<email>", "mode": "cloud", ...}'
echo ""
echo "Verify stderr logs contain: 'Mode upgraded: local -> cloud (Full cloud features via API)'"
echo ""
read -p "Press Enter after verifying Mode 3 status... "
echo ""

# --- Step 6: CRUD operations through BFF ---
echo "--- Step 6: CRUD operations through BFF ---"
echo ""
echo "Create a project:"
echo '  {"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"projects","arguments":{"action":"create","name":"Mode3 Test Project","description":"E2E verification"}}}'
echo ""
echo "Expected: Project created successfully with an ID."
echo "Verify: stderr logs show BFF routing (not local SQLite)."
echo ""

echo "List projects:"
echo '  {"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"projects","arguments":{"action":"list"}}}'
echo ""
echo "Expected: Project list includes 'Mode3 Test Project'."
echo ""

echo "Create a task:"
echo '  {"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"tasks","arguments":{"action":"create","project_id":"<project_id>","name":"Test Task","description":"Mode 3 CRUD verification"}}}'
echo ""
echo "Expected: Task created with an ID."
echo ""
read -p "Press Enter after verifying CRUD operations... "
echo ""

# --- Step 7: Token refresh verification ---
echo "--- Step 7: Token refresh (optional, requires waiting ~1 hour) ---"
echo ""
echo "To verify auto-refresh:"
echo "  1. Wait until the token expires (check expires_at in session.json)"
echo "  2. Call any authenticated operation (e.g., projects action=list)"
echo "  3. Verify stderr shows token refresh via BFF POST /auth/refresh"
echo "  4. Verify session.json updated with new tokens and expiry"
echo ""
echo "Alternatively, manually edit session.json to set expires_at to a past time,"
echo "then call auth action=status to trigger refresh."
echo ""
read -p "Press Enter to continue... "
echo ""

# --- Step 8: Logout ---
echo "--- Step 8: Logout ---"
echo "Call: auth action=logout"
echo ""
echo "MCP command:"
echo '  {"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"auth","arguments":{"action":"logout"}}}'
echo ""
echo "Expected: Session cleared. Session file removed."
echo "Verify: auth action=status returns logged_in=false."
echo "Note: Mode does NOT downgrade on logout (requires restart)."
echo ""
read -p "Press Enter after verifying logout... "
echo ""

# --- Summary ---
echo "=== Verification Summary ==="
echo ""
echo "Check off each step:"
echo "  [ ] Step 2: Mode 1 (ModeLocal) confirmed when unauthenticated"
echo "  [ ] Step 3: Browser login opened browser and completed OAuth flow"
echo "  [ ] Step 4: Session persisted to ~/.weft/session.json with tokens"
echo "  [ ] Step 5: Mode upgraded to ModeCloud (3) after login"
echo "  [ ] Step 6: CRUD operations routed through BFF (not local SQLite)"
echo "  [ ] Step 7: Token refresh works (optional)"
echo "  [ ] Step 8: Logout cleared session"
echo ""
echo "If all steps pass, Mode 3 end-to-end verification is complete."
