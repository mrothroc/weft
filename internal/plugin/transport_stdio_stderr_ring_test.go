package plugin

import (
	"strings"
	"testing"
)

// TestStderrRingBuffer_RetainsNewestEvictsOldest asserts the newest-wins
// eviction policy: once captured stderr exceeds maxCapturedStderrBytes, the
// OLDEST lines are dropped and the MOST RECENT bytes are retained. This is the
// behavior change from the earlier append-then-drop (oldest-wins) capture —
// for crash diagnostics the final lines a plugin printed before dying are the
// most useful.
func TestStderrRingBuffer_RetainsNewestEvictsOldest(t *testing.T) {
	tr := &StdioTransport{}

	// Each line is "lineNNNNNN" (>= 10 bytes) + newline. Write far more than
	// the cap so eviction must occur.
	const total = 20000
	lines := make([]string, total)
	for i := 0; i < total; i++ {
		// Distinct, fixed-width-ish content so we can assert presence/absence.
		line := "line-" + pad6(i)
		lines[i] = line
		tr.mu.Lock()
		tr.appendStderrLocked(line)
		tr.mu.Unlock()
	}

	captured := string(tr.Stderr())

	// Cap is respected.
	if len(captured) > maxCapturedStderrBytes {
		t.Fatalf("captured stderr len = %d, exceeds cap %d", len(captured), maxCapturedStderrBytes)
	}

	// The most-recent line MUST be present.
	last := lines[total-1]
	if !strings.Contains(captured, last) {
		t.Fatalf("most-recent line %q was evicted; captured tail: %q", last, tail(captured, 200))
	}

	// The oldest line MUST have been evicted (total output far exceeds cap).
	first := lines[0]
	if strings.Contains(captured, first) {
		t.Fatalf("oldest line %q was retained; eviction did not drop the front", first)
	}
}

// TestStderrRingBuffer_SingleOverCapLineKeepsTail asserts that a single line
// longer than the whole cap is truncated to its trailing cap bytes (its tail),
// not dropped entirely — so even one pathologically long final panic line
// keeps its most-recent end.
func TestStderrRingBuffer_SingleOverCapLineKeepsTail(t *testing.T) {
	tr := &StdioTransport{}

	// A single line of (cap + 100) bytes whose tail is a recognizable marker.
	const marker = "TAIL_MARKER_END"
	body := strings.Repeat("x", maxCapturedStderrBytes+100-len(marker))
	line := body + marker

	tr.mu.Lock()
	tr.appendStderrLocked(line)
	tr.mu.Unlock()

	captured := string(tr.Stderr())
	if len(captured) > maxCapturedStderrBytes {
		t.Fatalf("captured len = %d exceeds cap %d", len(captured), maxCapturedStderrBytes)
	}
	if !strings.HasSuffix(captured, marker+"\n") {
		t.Fatalf("over-cap line lost its tail marker; captured suffix: %q", tail(captured, 40))
	}
}

// TestStderrRingBuffer_UnderCapRetainsEverything asserts the no-eviction path:
// when total output is under the cap, every line is retained in order.
func TestStderrRingBuffer_UnderCapRetainsEverything(t *testing.T) {
	tr := &StdioTransport{}
	want := []string{"first", "second", "third"}
	for _, l := range want {
		tr.mu.Lock()
		tr.appendStderrLocked(l)
		tr.mu.Unlock()
	}
	captured := string(tr.Stderr())
	expected := strings.Join(want, "\n") + "\n"
	if captured != expected {
		t.Fatalf("captured = %q, want %q", captured, expected)
	}
}

func pad6(i int) string {
	s := itoa(i)
	for len(s) < 6 {
		s = "0" + s
	}
	return s
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
