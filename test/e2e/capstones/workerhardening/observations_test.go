//go:build darwin || linux

package workerhardening

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/fixturephase"
)

// Keep assertion receipts visible even when a refused mutant poll produces a
// large diagnostic tail. This writer never prints protocol frames or tokens.
type hardeningOutput struct {
	mu          sync.Mutex
	first, tail []byte
}

func (o *hardeningOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	const limit = 32 << 10
	if len(o.first) < limit {
		n := min(limit-len(o.first), len(data))
		o.first = append(o.first, data[:n]...)
	}
	o.tail = append(o.tail, data...)
	if len(o.tail) > limit {
		o.tail = append([]byte(nil), o.tail[len(o.tail)-limit:]...)
	}
	return len(data), nil
}
func (o *hardeningOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.first) < 32<<10 {
		return string(o.first)
	}
	return string(o.first) + "\n[bounded companion output]\n" + string(o.tail)
}

// hardeningAssertionLines keeps the assertion-bearing lines from a companion
// run even when a refused mutant poll produces a large diagnostic tail, and it
// keeps the continuation lines that Go's testing package indents beneath a kept
// line. A joined error printed with %v keeps its members on their own lines and
// only the first carries the _test.go location, so without this rule the later
// causes are invisible. hardeningOutput already bounds the text, so the
// retained set stays bounded.
func hardeningAssertionLines(text string) string {
	lines := []string{}
	diagnostics := 0
	continuation := false
	for _, line := range strings.Split(text, "\n") {
		kept := hardeningSlogError(line) || strings.HasPrefix(line, "WH_RENEW_LEASE ") || strings.HasPrefix(line, "WH_COMPLETE ") || strings.Contains(line, "_test.go:") || strings.Contains(line, "WH_PHASE ") || strings.Contains(line, "FAIL") || strings.Contains(line, "WARNING: DATA RACE") || strings.Contains(line, "adapter conformance:") || strings.Contains(line, "BLOCKED")
		if !kept && diagnostics < 12 && (strings.Contains(line, " ERROR ") || strings.Contains(line, "lease poll error")) {
			kept, diagnostics = true, diagnostics+1
		}
		if !kept && continuation && hardeningContinuationLine(line) {
			kept = true
		}
		if kept {
			lines = append(lines, line)
		}
		continuation = kept
	}
	return strings.Join(lines, "\n")
}

// hardeningContinuationLine reports whether a line is indented under the line
// it continues. Testing decorates a multi-line assertion message so every line
// after the first is indented; an ordinary diagnostic, teardown log or protocol
// frame starts at column zero.
func hardeningContinuationLine(line string) bool {
	return line != "" && (line[0] == ' ' || line[0] == '\t')
}

func hardeningSlogError(line string) bool {
	header, _, hasMessage := strings.Cut(strings.TrimSpace(line), " msg=")
	stamp, level, hasLevel := strings.Cut(header, " level=")
	return hasMessage && hasLevel && strings.HasPrefix(stamp, "time=") && level == "ERROR"
}

// Read the complete owner-side ledger independently of bounded diagnostics.
// Every raw attempt is retained without lease tokens or task/session material.
func assertHardeningDeadlineLedger(t *testing.T, root string) {
	t.Helper()
	data, err := hardeningReadFile(filepath.Clean(filepath.Join(root, "deadline-ledger.json")))
	if err != nil {
		t.Fatal("complete confirmed-deadline ledger missing")
	}
	var rows []struct {
		Worker, Round                                                    int
		Start, Receipt, ServerTime, ExpiresAt, Prior, Accepted, Observed time.Time
		Epoch                                                            uint64
		Transient                                                        bool
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	successes := make([]int, 8)
	first, last := make([]time.Time, 8), make([]time.Time, 8)
	for _, row := range rows {
		if row.Worker < 0 || row.Worker >= 8 || row.Round < 0 {
			t.Fatal("invalid ledger worker or round")
		}
		if !row.Transient {
			if row.ExpiresAt.Sub(row.ServerTime) != fixturephase.LeaseTTL || !row.Start.Before(row.Prior) || !row.Receipt.Before(row.Prior) || !row.Observed.Before(row.Prior) || !row.Observed.Before(row.Accepted) || !row.Accepted.After(row.Prior) {
				t.Fatal("raw/accepted renewal crossed confirmed authority")
			}
			successes[row.Worker]++
			if first[row.Worker].IsZero() {
				first[row.Worker] = row.Start
			}
			last[row.Worker] = row.Start
		}
	}
	for i := range 8 {
		if successes[i] < 3 || last[i].Sub(first[i]) <= 2*fixturephase.LeaseTTL {
			t.Fatal("incomplete multi-TTL ledger")
		}
	}
	t.Logf("complete confirmed-deadline ledger attempts=%d json=%s", len(rows), data)
}
