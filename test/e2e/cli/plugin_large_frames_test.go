package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func mustRunLargeFramesSetup(t *testing.T, home, db string, args ...string) []byte {
	t.Helper()
	binary := e2eutil.HeadBinary(t, "mustRunLargeFramesSetup")
	stdout, stderr, err := captureLargeFramesCLI(binary, home, db, args...)
	e2eutil.RequireCommandSuccess(t, append([]string{binary}, args...), string(stdout), stderr, err)
	if err := checkLargeFramesServingIdentity(stdout, args); err != nil {
		t.Fatal(err)
	}
	return stdout
}

func largeFramesCLI(t *testing.T, home, db string, args ...string) []byte {
	t.Helper()
	output, err := runLargeFramesCLI(e2eutil.HeadBinary(t, "largeFramesCLI"), home, db, args...)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

// runLargeFramesCLI can be called by workers: it never terminates a test goroutine.
func runLargeFramesCLI(binary, home, db string, args ...string) ([]byte, error) {
	stdout, stderr, err := captureLargeFramesCLI(binary, home, db, args...)
	if err != nil {
		// Do not print arguments: create/update carry the full synthetic texts.
		return nil, fmt.Errorf("%s %s failed: %w; stderr=%s", args[0], args[1], err, stderr)
	}
	if err := checkLargeFramesServingIdentity(stdout, args); err != nil {
		return nil, err
	}
	return stdout, nil
}

func captureLargeFramesCLI(binary, home, db string, args ...string) ([]byte, string, error) {
	// Reuse TestMain's verified host and private bundled cache. A shared fixture
	// HOME avoids materializing a fresh plugin for each of the 300 CLI writes.
	cmd := exec.Command(binary, args...)
	cmd.Dir = home
	cmd.Env = e2eutil.BuildTestEnv(home, db,
		"WEFT_HOME="+filepath.Join(home, ".weft"),
		"WEFT_RUNTIME_DIR="+filepath.Join(home, "runtime"),
		"WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.String(), err
}

func checkLargeFramesServingIdentity(stdout []byte, args []string) error {
	var identity struct {
		Meta struct {
			ServingPlugin struct {
				ID     string `json:"id"`
				Origin string `json:"origin"`
			} `json:"serving_plugin"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(stdout, &identity); err != nil {
		return fmt.Errorf("%s %s: decode serving identity: %w", args[0], args[1], err)
	}
	if p := identity.Meta.ServingPlugin; p.ID != "weft-local" || p.Origin != "bundled" {
		return fmt.Errorf("%s %s: wrong serving plugin: %+v", args[0], args[1], p)
	}
	return nil
}

func assertLargeFrameTaskList(t *testing.T, raw []byte, project string, descriptions map[string]string) {
	t.Helper()
	var page struct {
		Items      []map[string]json.RawMessage `json:"items"`
		Pagination struct {
			Limit   int  `json:"limit"`
			Offset  int  `json:"offset"`
			Count   int  `json:"count"`
			HasMore bool `json:"has_more"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode tasks list: %v", err)
	}
	p := page.Pagination
	n := len(descriptions)
	if p.Limit != 100 || p.Offset != 0 || p.Count != n || p.HasMore || len(page.Items) != n {
		t.Fatalf("pagination=%+v, items=%d; want limit=100, count/items=%d, offset=0, has_more=false", p, len(page.Items), n)
	}
	seen := make(map[string]bool, n)
	for _, item := range page.Items {
		var id, owner, description string
		for key, dst := range map[string]*string{"id": &id, "project_id": &owner, "description": &description} {
			if err := json.Unmarshal(item[key], dst); err != nil {
				t.Fatalf("list item: decode %s: %v", key, err)
			}
		}
		want, exists := descriptions[id]
		if !exists || seen[id] || owner != project {
			t.Fatalf("unexpected, duplicate, or incorrectly scoped task: id=%s, project=%s", id, owner)
		}
		seen[id] = true
		if description != want {
			t.Fatalf("task %s description changed: got %d bytes, want exact %d bytes", id, len(description), len(want))
		}
		for _, key := range []string{"design", "designs", "design_content", "content"} {
			if _, embedded := item[key]; embedded {
				t.Fatalf("task %s list unexpectedly embeds %s", id, key)
			}
		}
	}
	if len(seen) != len(descriptions) {
		t.Fatalf("listed %d unique tasks; want %d", len(seen), len(descriptions))
	}
	if strings.Contains(string(raw), strings.Repeat("d", 64)) {
		t.Fatal("task list contains the synthetic design payload")
	}
}

func TestCLI_TasksListLargeDesigns(t *testing.T) {
	started := time.Now()
	defer func() { t.Logf("scenario wall time: %s", time.Since(started)) }()
	const textBytes = 50 * 1024
	// The old host frame cap. Just enough 50 KiB designs, and later
	// descriptions, to exceed it once, so each list arm crosses it.
	const oldHostFrameCap = 1 << 20
	const tasks = oldHostFrameCap/textBytes + 1
	const author = "e2e-large-design-author"
	db := e2eutil.TestDB(t)
	home := t.TempDir()
	for _, dir := range []string{filepath.Join(home, ".weft"), filepath.Join(home, "runtime")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".weft", "config.json"), []byte(`{"mode":"basic"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, home)
	projectRaw := mustRunLargeFramesSetup(t, home, db, "projects", "create", "--name", "Large frame fixture")
	project := e2eutil.ExtractID(t, string(projectRaw))
	// Keep the existing six-section design shape and make its UTF-8 content
	// exactly 50 KiB, with a marker distinct from the task descriptions.
	baseDesign := testfixture.CanonicalDesign(e2eutil.ValidDesignContent)
	design := strings.Replace(baseDesign, "Test problem",
		strings.Repeat("d", textBytes-len(baseDesign)+len("Test problem")), 1)
	if len(design) != textBytes {
		t.Fatal("synthetic design size is not 50 KiB")
	}
	ids := make([]string, 0, tasks)
	descriptions := make(map[string]string, tasks)
	var firstDesignID string
	seedStarted := time.Now()
	for i := 0; i < tasks; i++ {
		raw := mustRunLargeFramesSetup(t, home, db, "tasks", "create", "--project-id", project, "--name", fmt.Sprintf("Large design task %03d", i))
		id := e2eutil.ExtractID(t, string(raw))
		if _, duplicate := descriptions[id]; duplicate {
			t.Fatalf("task create returned duplicate id %s", id)
		}
		ids = append(ids, id)
		descriptions[id] = ""
		raw = largeFramesCLI(t, home, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", id, "--agent-id", author}, design)...)
		var created struct {
			ID      string `json:"id"`
			TaskID  string `json:"task_id"`
			Content string `json:"content"`
			Author  string `json:"author"`
		}
		if err := json.Unmarshal(raw, &created); err != nil {
			t.Fatalf("design create %d: %v", i, err)
		}
		if created.ID == "" || created.TaskID != id || created.Content != design || created.Author != author {
			t.Fatalf("design create %d did not return the exact persisted task, author, and 50 KiB content", i)
		}
		if i == 0 {
			firstDesignID = created.ID
		}
	}
	t.Logf("%d public task/design creates: %s", tasks, time.Since(seedStarted))
	readDesign := func(t *testing.T) {
		t.Helper()
		raw := largeFramesCLI(t, home, db, "designs", "get_by_task", "--task-id", ids[0])
		var got struct {
			ID      string `json:"id"`
			TaskID  string `json:"task_id"`
			Content string `json:"content"`
			Author  string `json:"author"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.ID != firstDesignID || got.TaskID != ids[0] || got.Author != author || got.Content != design {
			t.Fatal("stored design readback differs from exact created design")
		}
	}
	readDesign(t)
	t.Run("design_only", func(t *testing.T) {
		raw := largeFramesCLI(t, home, db, "tasks", "list", "--project-id", project, "--limit", "100", "--json")
		assertLargeFrameTaskList(t, raw, project, descriptions)
		if tasks*textBytes <= oldHostFrameCap {
			t.Fatalf("%d designs of %d bytes do not exceed the old %d-byte cap", tasks, textBytes, oldHostFrameCap)
		}
		t.Logf("design-only list: %d bytes; this arm is non-discriminating if it passes with the old host cap", len(raw))
	})
	updateStarted := time.Now()
	for i, id := range ids {
		prefix := fmt.Sprintf("Synthetic description %03d: ", i)
		description := prefix + strings.Repeat("x", textBytes-len(prefix))
		descriptions[id] = description
	}
	// Two bounded workers amortize CLI startup while keeping every mutation on
	// the public plugin path. The fixture/store/cache are already initialized.
	binary := e2eutil.HeadBinary(t, "runLargeFramesCLI")
	updateErrors := make(chan error, 2)
	for worker := range 2 {
		go func() {
			for i := worker; i < len(ids); i += 2 {
				id := ids[i]
				if _, err := runLargeFramesCLI(binary, home, db, "tasks", "update", "--task-id", id, "--description", descriptions[id]); err != nil {
					updateErrors <- err
					return
				}
			}
			updateErrors <- nil
		}()
	}
	// Wait for both worker results before allowing fixture cleanup.
	for range 2 {
		if err := <-updateErrors; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("%d public description updates (two workers): %s", tasks, time.Since(updateStarted))
	readDesign(t)
	t.Run("heavy_descriptions", func(t *testing.T) {
		raw := largeFramesCLI(t, home, db, "tasks", "list", "--project-id", project, "--limit", "100", "--json")
		assertLargeFrameTaskList(t, raw, project, descriptions)
		if len(raw) <= oldHostFrameCap || len(raw) >= 16<<20 {
			t.Fatalf("heavy list has %d bytes; want above old 1 MiB cap and below 16 MiB", len(raw))
		}
		t.Logf("heavy list: %d bytes, %d exact descriptions, separate designs", len(raw), tasks)
	})
}
