package capstones

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// BF1 fixture material. The secret-name cases are references the deploy gate
// must not veto; the credential case is a real-looking literal that still must.
const (
	bf1SecretNamesContent = "# secret-name references; none of these literals is credential material\n" +
		"secret  = \"database-url\"\n" +
		"OWNER_SECRET = \"owner-key\"\n" +
		"X_REQUIRE_AUTH_TOKEN = \"true\"\n" +
		"cmd = \"--secret=\" + os.environ[env + \"_SECRET\"]\n"
	bf1CredentialContent = "aws_secret_access_key = \"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\"\n"
)

// bf1Exec runs the assembled binary in the fixture root and returns the raw
// exit/stdout/stderr. It is the tolerant sibling of e2eutil.CLIFixture.Run, which fails
// the test on any nonzero exit; the credential and needs_revision arms expect
// that exit.
func bf1Exec(t *testing.T, f e2eutil.CLIFixture, args ...string) e2eutil.CommandResult {
	t.Helper()
	return e2eutil.ExecCommand(t, f.Root, f.Env, 30*time.Second, f.Binary, append([]string{"--db", f.DB}, args...)...)
}

// bf1Write commits a regular tracked text file under root.
func bf1Write(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// bf1Git runs git in the fixture root with deterministic identity. The fixture
// env suppresses system/global config, so identity is passed per invocation.
func bf1Git(t *testing.T, f e2eutil.CLIFixture, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.Root}, args...)...)
	cmd.Env = append(append([]string{}, f.Env...),
		"GIT_AUTHOR_NAME=BF1 fixture", "GIT_AUTHOR_EMAIL=bf1@example.invalid",
		"GIT_COMMITTER_NAME=BF1 fixture", "GIT_COMMITTER_EMAIL=bf1@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// bf1CommitGit turns the fixture root into a clean committed checkout holding
// exactly the supplied files. The runtime state dirs the fixture creates are
// ignored so releasecode.Clean sees a clean tree.
func bf1CommitGit(t *testing.T, f e2eutil.CLIFixture, files map[string]string) {
	t.Helper()
	bf1Git(t, f, "init", "-q", "-b", "main")
	bf1Write(t, f.Root, ".gitignore", ".weft/\nprivate/\n")
	for name, body := range files {
		bf1Write(t, f.Root, name, body)
	}
	bf1Git(t, f, "add", ".")
	bf1Git(t, f, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "bf1 fixture")
}

// bf1CommitFile writes one more file and commits it, keeping the tree clean
// for a follow-up release-scoped review.
func bf1CommitFile(t *testing.T, f e2eutil.CLIFixture, name, body string) {
	t.Helper()
	bf1Write(t, f.Root, name, body)
	bf1Git(t, f, "add", name)
	bf1Git(t, f, "-c", "commit.gpgsign=false", "commit", "-q", "-m", name)
}

// bf1Evidence is the subset of the persisted release-review evidence this
// capstone asserts. Provider fields are promoted (embedded), so policy_version
// is top-level in evidence_json.
type bf1Evidence struct {
	Version  int    `json:"evidence_version"`
	Complete bool   `json:"complete"`
	Policy   string `json:"policy_version"`
	Provider string `json:"provider_id"`
}

// bf1ReadEvidence reads the LATEST release-scoped code-review row. Copy of the
// read shape in test/e2e/runtime/release_review_deploy_test.go.
func bf1ReadEvidence(t *testing.T, f e2eutil.CLIFixture, release string) (verdict string, ev bf1Evidence, raw string) {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.Root, ".weft", "sdlc.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()
	if err := db.QueryRow("SELECT verdict,evidence_json FROM review_results WHERE release_id=? AND review_type='code' ORDER BY rowid DESC LIMIT 1", release).Scan(&verdict, &raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	return verdict, ev, raw
}

// bf1HasVetoSeverity reports whether any finding carries an upper-cased
// HIGH/CRITICAL severity, and the severities seen for the failure message.
func bf1HasVetoSeverity(t *testing.T, m map[string]any) (bool, []string) {
	t.Helper()
	veto := false
	seen := []string{}
	for _, finding := range e2eutil.FindingRows(t, m) {
		severity, _ := finding["severity"].(string)
		seen = append(seen, severity)
		if strings.EqualFold(strings.TrimSpace(severity), "HIGH") || strings.EqualFold(strings.TrimSpace(severity), "CRITICAL") {
			veto = true
		}
	}
	return veto, seen
}
