package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAFLeaseLessRefusal(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	sdlcPath := filepath.Join(root, ".weft", "sdlc.db")
	if _, stderr, err := e2eutil.RunCLI(t, sdlcPath, "projects", "create", "--name", "Lease-less refusal"); err != nil {
		t.Fatalf("initialize: %v %s", err, stderr)
	}
	sdlc := e2eutil.OpenCapstoneDB(t, sdlcPath)
	var before, after int
	if err := sdlc.QueryRow("SELECT count(*) FROM task_progress").Scan(&before); err != nil {
		t.Fatal(err)
	}
	daemonPath := filepath.Join(root, ".weft", "daemon.db")
	_, statErr := os.Stat(daemonPath)
	var escalationBefore int
	if statErr == nil {
		if err := e2eutil.OpenCapstoneDB(t, daemonPath).QueryRow("SELECT count(*) FROM " + e2eutil.EscalationHistoryTable + "").Scan(&escalationBefore); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(statErr) {
		t.Fatal(statErr)
	}
	exit, envelope, _ := gateCLI(t, root, "missing", "--surface", "review", "--evidence", "{}")
	if exit != 5 || envelope["code"] != "PLUGIN_UNAVAILABLE" || envelope["passed"] != nil {
		t.Fatalf("exit=%d envelope=%v", exit, envelope)
	}
	details := envelope["error"].(map[string]any)["details"].(map[string]any)
	guidance, _ := envelope["guidance"].(string)
	if details["reason"] != "provider_unavailable" || !strings.Contains(guidance, "declares the gate") || !strings.Contains(guidance, "on_unavailable") {
		t.Fatalf("missing refusal guidance: %v", envelope)
	}
	if err := sdlc.QueryRow("SELECT count(*) FROM task_progress").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("lease-less call wrote task_progress: %d -> %d", before, after)
	}
	if os.IsNotExist(statErr) {
		if _, err := os.Stat(daemonPath); !os.IsNotExist(err) {
			t.Fatalf("lease-less call created daemon.db: %v", err)
		}
	} else {
		var escalationAfter int
		if err := e2eutil.OpenCapstoneDB(t, daemonPath).QueryRow("SELECT count(*) FROM " + e2eutil.EscalationHistoryTable + "").Scan(&escalationAfter); err != nil {
			t.Fatal(err)
		}
		if escalationAfter != escalationBefore {
			t.Fatalf("lease-less call wrote escalations: %d -> %d", escalationBefore, escalationAfter)
		}
	}
}
