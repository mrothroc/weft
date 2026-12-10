package mcp

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var retiredDispatchDoc = regexp.MustCompile("(?i)" +
	"\\bdaemon\\s+run\\b|\\baction\\s*=\\s*[`\x22']?run\\b|" +
	`\{\{\s*invoke\s+"daemon"\s+"run"|\bthe retired raw execution action\b`)

func TestServedDocsAndSkillsExcludeRetiredDispatch(t *testing.T) {
	for _, example := range []string{"daemon\n run", "action = `run`", `{{invoke "daemon" "run"}}`} {
		if !retiredDispatchDoc.MatchString(example) {
			t.Fatalf("retired invocation escaped scan: %q", example)
		}
	}
	if retiredDispatchDoc.MatchString("daemon runs once") {
		t.Fatal("ordinary prose matched a retired invocation")
	}
	root := filepath.Join("..", "..")
	for _, dir := range []string{
		"internal/mcp/docs", "sdlc-contract/docs", "plugins/weft-local/docs",
		"internal/plugin/bundled/staged/weft-local/docs", "internal/plugin/bundled/staged/weft-local/skills",
		"plugins/weft-local/skills", "plugins/weft-platform/skills", "plugins/weft-sdlc/skills", "plugins/weft-sdlc/commands",
	} {
		paths, err := filepath.Glob(filepath.Join(root, dir, "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("no Markdown scanned in %s: %v", dir, err)
		}
		for _, path := range paths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if match := retiredDispatchDoc.FindStringIndex(string(body)); match != nil {
				t.Errorf("%s:%d: retired dispatch reference", path, 1+strings.Count(string(body[:match[0]]), "\n"))
			}
		}
	}
}
