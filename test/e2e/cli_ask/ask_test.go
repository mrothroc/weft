//go:build unix

package cli_ask

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) { e2eutil.RunTests(m) }

type session struct {
	t                           *testing.T
	dir, home, db, bin, pid, id string
}

func scratch(t *testing.T) *session {
	s := &session{t: t, dir: e2eutil.InitializedProject(t), home: t.TempDir(), db: e2eutil.TestDB(t), bin: t.TempDir(), id: "owner"}
	if err := os.Symlink(e2eutil.HeadBinary(t, "ask"), filepath.Join(s.bin, "weft")); err != nil {
		t.Fatal(err)
	}
	s.pid = e2eutil.ExtractID(t, s.cli("projects", "create", "--name", "scratch"))
	return s
}

func (s *session) cli(args ...string) string { return e2eutil.MustRunCLI(s.t, s.db, args...) }

func (s *session) run(ok bool, action string, args ...string) string {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 13*time.Second)
	defer cancel()
	script := filepath.Join(e2eutil.FindRepoRoot(), "plugins/weft-sdlc/hooks/weft-ask.py")
	cmd := exec.CommandContext(ctx, "python3", append([]string{"-I", script, action, s.pid}, args...)...)
	cmd.Dir = s.dir
	cmd.Env = e2eutil.BuildTestEnv(s.home, s.db, "CLAUDE_CODE_SESSION_ID="+s.id, "PATH="+s.bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if (err == nil) != ok || ctx.Err() != nil {
		s.t.Fatalf("%s: %v: %s", action, err, out)
	}
	return string(out)
}

func (s *session) ask() string {
	out := s.run(true, "ask", "Wait?", "Yes", "No ✓")
	fields := strings.Fields(out)
	if len(fields) < 2 || fields[0] != "Filed" {
		s.t.Fatalf("missing filing receipt: %s", out)
	}
	return fields[1]
}

func (s *session) list(view string, n int) string {
	raw := s.cli("decisions", "list", "--project-id", s.pid, "--view", view, "--output-format", "json")
	var page struct{ Items []json.RawMessage }
	if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Items) != n {
		s.t.Fatalf("want %d %s, got %d: %s", n, view, len(page.Items), raw)
	}
	return raw
}

func containsAll(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("missing %q in %q", w, out)
		}
	}
}

func TestAskRoundTrip(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	containsAll(t, s.list("requests", 1), id, "choice_2", "record")
	s.cli("decisions", "answer", "--request-id", id, "--option", "choice_2", "--note", "Monday", "--decided-by", "human")
	containsAll(t, s.run(true, "check"), id, "Wait?", "choice_2", "No ✓", "Monday", "knowledge_decision_id")
	if strings.Contains(s.run(true, "check"), id) {
		t.Fatal("duplicate delivery")
	}
}

func TestAskBounds(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	containsAll(t, s.run(true, "check"), id, "1 pending")
	realBin := s.bin
	s.bin = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.bin, "weft"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s.run(false, "record", "--settle", id, "choice_1")
	s.bin = realBin
	containsAll(t, s.list("requests", 1), id)
	s.cli("decisions", "cancel", "--request-id", id, "--note", "obsolete")
	containsAll(t, s.run(true, "check"), "cancelled", "obsolete", "no approval")
	s.id = ""
	containsAll(t, s.run(false, "ask", "Q", "A"), "CLAUDE_CODE_SESSION_ID")
	s.id = "owner"
	s.bin = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.bin, "weft"), []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	containsAll(t, s.run(false, "ask", "Q", "A"), "before retry")
	if time.Since(start) > 10*time.Second {
		t.Fatal("ask exceeded 10 seconds")
	}
}

func TestRecordChat(t *testing.T) {
	s := scratch(t)
	a, b := s.ask(), s.ask()
	s.id = "other"
	foreign := s.ask()
	s.id = "owner"
	out := s.run(false, "record")
	containsAll(t, out, "2 pending decisions, 0 blocking", a, b)
	if strings.Contains(out, foreign) {
		t.Fatal("foreign session")
	}
	const reply = " Wait until Monday\nplease. "
	for _, args := range [][]string{
		{"--settle", a, reply},
		{"--settle", a, reply, "--keep", foreign},
		{"--settle", a, reply, "--keep", a, "--keep", b},
		{"--settle", a, " ", "--keep", b},
	} {
		s.run(false, "record", args...)
	}
	s.list("records", 0)
	s.run(true, "record", "--settle", a, reply, "--keep", b)
	containsAll(t, s.list("requests", 2), b, foreign)
	records := s.list("records", 1)
	raw := s.cli("decisions", "await", "--request-id", a, "--timeout-seconds", "0")
	var result struct {
		Request struct {
			State  string
			Answer struct {
				Note, Option string
				Role         string `json:"decided_by"`
				KnowledgeID  string `json:"knowledge_decision_id"`
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	got := result.Request.Answer
	if result.Request.State != "answered" || got.Note != reply || got.Option != "record" || got.Role != "human" || got.KnowledgeID == "" {
		t.Fatalf("bad chat receipt: %s", raw)
	}
	containsAll(t, records, a, got.KnowledgeID)

	// Unrelated human knowledge requires an explicit keep, even after a settlement.
	s.run(false, "record", "--title", "Other", "--rationale", "Separate choice")
	s.run(true, "record", "--keep", b, "--title", "Other", "--rationale", "Separate choice")
	s.list("records", 2)
	containsAll(t, s.run(true, "record", "--settle", b, "choice_2"), `"option": "choice_2"`)
	containsAll(t, s.list("requests", 1), foreign)
}
