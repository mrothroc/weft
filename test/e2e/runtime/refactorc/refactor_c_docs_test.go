package refactorc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// docsFixturePlugin writes one project-local plugin directory beneath the temp
// project and returns the manifest bytes written.
func docsFixturePlugin(t *testing.T, root, name, manifest string, files map[string]string) []byte {
	t.Helper()
	dir := filepath.Join(root, ".weft", "plugins", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir plugin %s: %v", name, err)
	}
	for file, body := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil { // #nosec G306 -- test-owned fixture beneath the isolated temp project.
			t.Fatalf("write %s/%s: %v", name, file, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o600); err != nil { // #nosec G306 -- test-owned fixture beneath the isolated temp project.
		t.Fatalf("write %s/plugin.yaml: %v", name, err)
	}
	return []byte(manifest)
}

// docsToolList renders the MCP tools/list tool array canonically, so a
// byte-identical comparison is about the served catalog and not about the
// server's map or array ordering.
func docsToolList(t *testing.T, session *e2eutil.MCPSession) string {
	t.Helper()
	resp := session.Send("tools/list", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("tools/list error: %s", string(resp.Error))
	}
	var payload struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &payload); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	names := make([]string, 0, len(payload.Tools))
	for _, tool := range payload.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

func docsList(t *testing.T, session *e2eutil.MCPSession) string {
	t.Helper()
	return e2eutil.ToolText(t, session.CallTool("docs", map[string]any{"action": "list"}))
}

func docsGet(t *testing.T, session *e2eutil.MCPSession, topic string) string {
	t.Helper()
	return e2eutil.ToolText(t, session.CallTool("docs", map[string]any{"action": "get", "topic": topic}))
}

// TestRefactorC_DocsPublicationRefresh drives the MCP documentation surface
// against a fixed project-local plugin set: one plugin declaring a doc topic,
// and two plugins whose same-rank tool-name collision drops that tool for both.
//
// It proves the post-C5 publication boundary end to end through the real MCP
// docs surface:
//
//   - `docs list` observes the plugin's declared topic and its manifest
//     observation digest (source_sha256) for the ORIGINAL manifest;
//   - after the doc body and the MANIFEST change and the request-time refresh
//     runs (every `docs list`/`docs get` refreshes live), `docs get` serves the
//     new body and `docs list` reports the NEW manifest digest;
//   - the MCP tool catalog is byte-identical before and after, so publication is
//     independent of tool selection, and the colliding tool is served by neither
//     same-rank owner.
//
// The "captured before C5 and re-run after" characterization of the docs
// surface is owned by internal/app's TestBundleDocsPublicationCharacterization
// (unchanged since the pre-extraction characterization commit) and is cited in
// the task report rather than duplicated here.
func TestRefactorC_DocsPublicationRefresh(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o700); err != nil {
		t.Fatal(err)
	}

	const topic = "refactor-c-topic"
	originalBody := "refactor-c original body\n"
	manifestOriginal := docsFixturePlugin(t, root, "rc-assets",
		"name: rc-assets\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n    - {topic: "+topic+", description: ORIGINAL, path: body.md}\n",
		map[string]string{"body.md": originalBody})

	// Two same-rank (project) plugins declaring the same tool name. The
	// catalog drops both colliding entries; `steady` from alpha survives.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(server.Close)
	toolManifest := func(name string, tools string) string {
		return fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: http\nendpoint: %q\nbundle:\n  tools:\n%s", name, server.URL, tools)
	}
	docsFixturePlugin(t, root, "rc-alpha", toolManifest("rc-alpha",
		"    - {name: collision, schema: {type: object}}\n    - {name: steady, schema: {type: object}}\n"), nil)
	docsFixturePlugin(t, root, "rc-beta", toolManifest("rc-beta",
		"    - {name: collision, schema: {type: object}}\n"), nil)

	dbPath := filepath.Join(root, ".weft", "sdlc.db")
	session := e2eutil.StartMCPWithBinary(t, e2eutil.HeadBinary(t, "refactor C docs MCP"), dbPath, root,
		e2eutil.BuildTestEnv(home, dbPath, "WEFT_PROJECT_ROOT="+root)...)

	beforeList := docsList(t, session)
	if !strings.Contains(beforeList, "**"+topic+"**: ORIGINAL") {
		t.Fatalf("docs list does not publish the ORIGINAL topic:\n%s", beforeList)
	}
	if digest := docs.Digest(string(manifestOriginal)); !strings.Contains(beforeList, "source_sha256="+digest) {
		t.Fatalf("docs list does not report the ORIGINAL manifest observation %s:\n%s", digest, beforeList)
	}
	if body := docsGet(t, session, topic); body != originalBody {
		t.Fatalf("docs get %s = %q, want %q", topic, body, originalBody)
	}
	beforeTools := docsToolList(t, session)
	if !strings.Contains(beforeTools, "steady") {
		t.Fatalf("collision fixture did not serve steady:\n%s", beforeTools)
	}
	if strings.Contains(beforeTools, "collision") {
		t.Fatalf("same-rank tool-name collision was served:\n%s", beforeTools)
	}

	// Change the doc body AND the manifest (the manifest edit changes
	// source_sha256; the body edit changes the served bytes).
	newBody := "refactor-c live body\n"
	manifestUpdated := docsFixturePlugin(t, root, "rc-assets",
		"name: rc-assets\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n    - {topic: "+topic+", description: UPDATED, path: body.md}\n",
		map[string]string{"body.md": newBody})

	// The refresh runs on the next docs request; no MCP restart.
	afterList := docsList(t, session)
	afterBody := docsGet(t, session, topic)
	afterTools := docsToolList(t, session)

	if afterBody != newBody {
		t.Fatalf("docs get after refresh = %q, want %q", afterBody, newBody)
	}
	if !strings.Contains(afterList, "**"+topic+"**: UPDATED") {
		t.Fatalf("docs list did not refresh the topic description:\n%s", afterList)
	}
	updatedDigest := docs.Digest(string(manifestUpdated))
	if updatedDigest == docs.Digest(string(manifestOriginal)) {
		t.Fatal("fixture manifest edit did not change the digest; the observation assertion would be vacuous")
	}
	if !strings.Contains(afterList, "source_sha256="+updatedDigest) {
		t.Fatalf("docs list did not report the UPDATED manifest observation %s:\n%s", updatedDigest, afterList)
	}
	if afterTools != beforeTools {
		t.Fatalf("doc publication changed the MCP tool catalog:\nbefore=%q\nafter =%q", beforeTools, afterTools)
	}
}
