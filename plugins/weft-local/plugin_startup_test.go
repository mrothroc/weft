package weftlocal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

func TestPluginInitProgressKeepsStoreLazy(t *testing.T) {
	db := filepath.Join(t.TempDir(), "unused.db")
	var out bytes.Buffer
	p, err := New(db, WithInitTrace(initdiag.NewTrace(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("constructor opened database: %v", err)
	}
	c := initdiag.NewCollector(time.Now(), nil)
	for _, line := range strings.Split(out.String(), "\n") {
		c.Observe(line)
	}
	s := c.Snapshot()
	for _, phase := range []string{"plugin.root_resolution", "plugin.git_common_dirs", "plugin.lazy_store", "plugin.services", "plugin.handlers"} {
		if !strings.Contains(s.Timings, phase+":") {
			t.Fatalf("constructor phase missing %s: %s", phase, out.String())
		}
	}
	if s.Truncated || s.State != "no_active_marker" {
		t.Fatalf("invalid constructor phase ordering: %+v", s)
	}
}
