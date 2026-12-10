//go:build darwin || linux

package adhocorch

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// aoDiagnoseOnFailure logs, only when t has failed, everything a lost host
// lease leaves behind. The failure messages excerpt the CLI output to 512
// bytes, and the CLI prints only the outermost errors, so the effect call
// that revoked the grant is otherwise never named. A passing run logs nothing
// and pays one t.Failed check.
//
// result points at the subtest's CLI result; it may still be empty when the
// failure happens before the run returns.
func aoDiagnoseOnFailure(t *testing.T, f aoFixture, result *aoResult) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// The CLI evidence is logged before the lease store is opened, so a
		// store that cannot be read never hides it.
		t.Log(aoCLIDiagnostics(result))
		t.Log(aoLeaseStoreDiagnostics(t, f.daemonDB))
	})
}

// aoCLIDiagnostics renders the untruncated wire transcript and the CLI's error
// output with one cause per line. errors.Join renders each joined cause on its
// own line, and that is the only form of the chain that crosses the process
// boundary.
func aoCLIDiagnostics(result *aoResult) string {
	var b strings.Builder
	b.WriteString("AO diagnostics (logged only on failure)\n")
	if result == nil || (result.out == "" && result.stderr == "" && result.args == nil) {
		b.WriteString("no CLI result captured: the subtest failed before the run returned\n")
		return b.String()
	}
	fmt.Fprintf(&b, "command: %v exit=%d\n", result.args, result.code)
	fmt.Fprintf(&b, "wire transcript (complete, %d lines):\n%s\n", aoLineCount(result.out), result.out)
	b.WriteString("error chain (CLI stderr, one cause per line):\n")
	aoWriteCauses(&b, result.stderr)
	return b.String()
}

// aoLeaseStoreDiagnostics renders the host lease store: every grant, every
// task binding with its recorded cause (retainAfterTransportFailure stores the
// joined cause through HoldTaskBinding), and every effect operation in order.
func aoLeaseStoreDiagnostics(t *testing.T, path string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "host lease store %s:\n", path)
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintf(&b, "  unavailable: %v\n", err)
		return b.String()
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, path)
	aoDumpRows(&b, db, "grants",
		`SELECT lease_token, run_id, attempt, generation, state, granted_at, expires_at, COALESCE(terminal_operation_id,'') FROM adhoc_grants ORDER BY granted_at`,
		func(rows *sql.Rows) (string, string, error) {
			var token, run, state, granted, expires, terminal string
			var attempt, generation int64
			err := rows.Scan(&token, &run, &attempt, &generation, &state, &granted, &expires, &terminal)
			return fmt.Sprintf("lease=%s run=%s attempt=%d generation=%d state=%s granted=%s expires=%s terminal_operation=%s",
				token, run, attempt, generation, state, granted, expires, terminal), "", err
		})
	aoDumpRows(&b, db, "task bindings",
		`SELECT binding_id, lease_token, phase, task_ref, COALESCE(last_error,'') FROM adhoc_task_bindings ORDER BY binding_id`,
		func(rows *sql.Rows) (string, string, error) {
			var binding, token, phase, task, lastError string
			err := rows.Scan(&binding, &token, &phase, &task, &lastError)
			return fmt.Sprintf("binding=%s lease=%s phase=%s task=%s", binding, token, phase, task), lastError, err
		})
	aoDumpRows(&b, db, "operations",
		`SELECT operation_id, kind, state, created_at, COALESCE(confirmed_at,''), length(payload), COALESCE(CAST(receipt AS TEXT),'') FROM adhoc_operations ORDER BY created_at, operation_id`,
		func(rows *sql.Rows) (string, string, error) {
			var operation, kind, state, created, confirmed, receipt string
			var payloadBytes int64
			err := rows.Scan(&operation, &kind, &state, &created, &confirmed, &payloadBytes, &receipt)
			return fmt.Sprintf("operation=%s kind=%s state=%s created=%s confirmed=%s payload_bytes=%d receipt=%s",
				operation, kind, state, created, confirmed, payloadBytes, receipt), "", err
		})
	return b.String()
}

// aoDumpRows writes one line per row and, under it, the row's recorded cause
// one line per joined error. A query error is reported in place: this runs only
// after a failure, and the remaining sections are still worth printing.
func aoDumpRows(b *strings.Builder, db *sql.DB, section, query string, scan func(*sql.Rows) (string, string, error)) {
	fmt.Fprintf(b, "  %s:\n", section)
	rows, err := db.Query(query)
	if err != nil {
		fmt.Fprintf(b, "    query failed: %v\n", err)
		return
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		line, cause, err := scan(rows)
		if err != nil {
			fmt.Fprintf(b, "    scan failed: %v\n", err)
			return
		}
		n++
		fmt.Fprintf(b, "    %s\n", line)
		if cause != "" {
			b.WriteString("      recorded cause:\n")
			for _, l := range strings.Split(strings.TrimRight(cause, "\n"), "\n") {
				fmt.Fprintf(b, "        %s\n", l)
			}
		}
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(b, "    iteration failed: %v\n", err)
	}
	if n == 0 {
		b.WriteString("    (none)\n")
	}
}

func aoWriteCauses(b *strings.Builder, stderr string) {
	n := 0
	for _, line := range strings.Split(stderr, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		n++
		fmt.Fprintf(b, "  [%d] %s\n", n, line)
	}
	if n == 0 {
		b.WriteString("  (empty)\n")
	}
}

func aoLineCount(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
}
