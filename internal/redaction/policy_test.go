package redaction

import (
	"runtime"
	"strings"
	"testing"
)

func streamText(s *Stream, parts ...string) string {
	var out []string
	for _, p := range parts {
		out = append(out, s.Push(p)...)
	}
	return strings.Join(append(out, s.Finish()...), "")
}
func TestStreamOriginalPEMMixedInventory(t *testing.T) {
	text := "before\n-----BEGIN PRIVATE KEY-----\nsecretkeymaterial\n-----END PRIVATE KEY-----\nafter\n"
	for cut := 0; cut <= len(text); cut++ {
		s := NewStreamWithOptions(New("ABCDEFGH"), StreamOptions{Mode: SharedFragments, Patterns: true})
		got := streamText(s, text[:cut], text[cut:])
		if strings.Contains(got, "secretkeymaterial") || !strings.Contains(got, "before") || !strings.Contains(got, "after") {
			t.Fatalf("original PEM context lost at cut %d: %q", cut, got)
		}
	}
}
func TestStreamOriginalPatternMaskUnion(t *testing.T) {
	s := NewStreamWithOptions(New("ABCDEFGH", "fixsecret"), StreamOptions{Mode: SharedFragments, Patterns: true})
	got := streamText(s, "oooo\nAuthorization: Bearer vvvvvvvv\npassword=fixsecretzzzz\nwwww\n")
	for _, raw := range []string{"vvvvvvvv", "fixsecret", "zzzz"} {
		if strings.Contains(got, raw) {
			t.Fatalf("pattern/literal union lost: %q", got)
		}
	}
	if !strings.Contains(got, "oooo") || !strings.Contains(got, "wwww") {
		t.Fatal("ordinary controls lost")
	}
}
func TestStreamPolicyFinishMasksContext(t *testing.T) {
	for _, text := range []string{"-----BEGIN PRIVATE KEY-----\nsecretkeymaterial", "-----BE"} {
		got := streamText(NewStreamWithOptions(New("ABCDEFGH"), StreamOptions{Mode: SharedFragments, Patterns: true}), text)
		if strings.Contains(got, "secretkeymaterial") || strings.Contains(got, "-----BE") {
			t.Fatalf("unresolved policy context emitted: %q", got)
		}
	}
}
func BenchmarkStreamCaptureAllocation(b *testing.B) {
	b.ReportAllocs()
	for n := 0; n < b.N; n++ {
		m := New("aaaaaaaa", "aaaaaaaab", "ABCDEFGH")
		s := NewStreamWithOptions(m, StreamOptions{Mode: SharedFragments, Patterns: true})
		for j := 0; j < 8; j++ {
			_ = s.Push(strings.Repeat("a", 32<<10))
		}
		_ = s.Finish()
	}
}
func TestCaptureAllocationBudget(t *testing.T) {
	result := testing.Benchmark(BenchmarkStreamCaptureAllocation)
	t.Logf("overlapping fragments in repeated bytes: %s; %s", result.String(), result.MemString())
	if result.AllocedBytesPerOp() >= 64<<20 {
		t.Fatalf("capture allocation exceeds budget: %d", result.AllocedBytesPerOp())
	}
}

func TestMatcherIntervalAllocationBudget(t *testing.T) {
	secrets := make([]string, 64)
	for n := range secrets {
		secrets[n] = strings.Repeat("a", n+8)
	}
	matcher := New(secrets...)
	text := []byte(strings.Repeat("a", 32<<10))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	intervals := matcher.Intervals(text)
	runtime.ReadMemStats(&after)
	if len(intervals) != 1 || intervals[0] != [2]int{0, len(text)} {
		t.Fatal("incorrect overlapping union")
	}
	bytes := after.TotalAlloc - before.TotalAlloc
	t.Logf("64 self-overlapping literals, 32 KiB input: %d allocated bytes", bytes)
	if bytes >= 64<<20 {
		t.Fatalf("interval merging exceeds capture budget: %d", bytes)
	}
}

func TestStreamOriginalPolicyMemoryBound(t *testing.T) {
	s := NewStreamWithOptions(New("ABCDEFGH"), StreamOptions{Mode: SharedFragments, Patterns: true})
	for n := 0; n < 32; n++ {
		_ = s.Push(strings.Repeat("plain ", 4096))
		if len(s.raw) > PolicyWindow {
			t.Fatalf("policy carry exceeded bound: %d", len(s.raw))
		}
	}
	_ = s.Finish()
	if len(s.raw) != 0 || len(s.records) != 0 {
		t.Fatal("finish retained raw/context bytes")
	}
}
func TestStreamUpdateMatcherPreservesCarry(t *testing.T) {
	s := NewStream(New("abcdefgh"))
	out := s.Push("abc")
	s.UpdateMatcher(New("abcdefgh", "ijklmnop"))
	out = append(out, s.Push("defgh")...)
	out = append(out, s.Finish()...)
	if strings.Join(out, "") != Marker+Marker {
		t.Fatalf("inventory update lost carry: %q", out)
	}
}
func BenchmarkMatcherIntervalsCapture(b *testing.B) {
	secrets := make([]string, 64)
	for n := range secrets {
		secrets[n] = strings.Repeat("a", n+8)
	}
	m := New(secrets...)
	text := []byte(strings.Repeat("a", 32<<10))
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = m.Intervals(text)
	}
}

func TestMatcherReplaceAllocationBudget(t *testing.T) {
	m := New("aaaaaaaa")
	text := strings.Repeat("a", 8<<20)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := m.Replace(text)
	runtime.ReadMemStats(&after)
	if got != Marker {
		t.Fatal("replace did not preserve one overlapping union")
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("8 MiB repeated atomic diagnostic: %d allocated bytes", allocated)
	if allocated >= 64<<20 {
		t.Fatalf("atomic replacement exceeds capture budget: %d", allocated)
	}
}

func TestStreamLongSecretBeyondLegacyCarry(t *testing.T) {
	secret := strings.Repeat("qz", 8192)
	s := NewStream(New(secret))
	if out := s.Push(secret[:12000]); len(out) != 0 {
		t.Fatal("long pending prefix released before completion")
	}
	out := append(s.Push(secret[12000:]), s.Finish()...)
	if strings.Contains(strings.Join(out, ""), "qz") {
		t.Fatal("long split secret fragment survived")
	}
}
func TestStreamSharedInvalidUTF8Fragments(t *testing.T) {
	secret := string([]byte{0xff, 0x80, 'A', 'B', 'C', 'D', 'E', 'F'})
	got := streamText(NewStreamWithOptions(New(secret), StreamOptions{Mode: SharedFragments}), "plain "+secret+" ordinary")
	if got != "plain "+Marker+" ordinary" {
		t.Fatalf("invalid bytes escaped shared policy: %q", got)
	}
}

func TestStreamRecordPolicyPEMOriginalEveryCut(t *testing.T) {
	text := "-----BEGIN PRIVATE KEY-----\nsecretkeymaterial\n-----END PRIVATE KEY-----\n"
	for cut := 1; cut < len(text); cut++ {
		s := NewStreamWithOptions(New("BEGIN PRIVATE KEY"), StreamOptions{Patterns: true, PolicyRecords: true})
		got := append(s.Push(text[:cut]), s.Push(text[cut:])...)
		got = append(got, s.Push("ordinary after")...)
		got = append(got, s.Finish()...)
		all := strings.Join(got, "")
		if strings.Contains(all, "secretkeymaterial") || !strings.Contains(all, "ordinary after") {
			t.Fatalf("record PEM context lost at cut=%d: %s", cut, all)
		}
	}
	s := NewStreamWithOptions(New("distinct-secret"), StreamOptions{Patterns: true, PolicyRecords: true})
	if got := s.Push("ordinary immediate"); len(got) != 1 || got[0] != "ordinary immediate" {
		t.Fatalf("record policy delayed ordinary progress: %q", got)
	}
}

func TestStreamRecordPolicyPreservesPhysicalLines(t *testing.T) {
	s := NewStreamWithOptions(New("BEGIN PRIVATE KEY"), StreamOptions{Patterns: true, PolicyRecords: true, PolicyLines: true})
	var out []string
	for _, line := range []string{"-----BEGIN PRIVATE KEY-----", "secretkeymaterial", "-----END PRI", "VATE KEY-----", "secretkeymaterialcontinued", "-----END PRIVATE KEY-----", "ordinary after"} {
		out = append(out, s.Push(line)...)
	}
	out = append(out, s.Finish()...)
	all := strings.Join(out, "")
	if strings.Contains(all, "secretkeymaterial") || !strings.Contains(all, "ordinary after") {
		t.Fatal("physical line boundaries lost PEM state: " + all)
	}
}

func TestReplaceWithPolicyTokenEndsWithInventoryPrefix(t *testing.T) {
	m := New("overlapping-credential")
	// A single missing byte takes the first token below the policy minimum.
	for _, token := range []string{"sk-123456789abcdefo", "sk-9876543210zyxwvutsrqpo"} {
		if got := m.ReplaceWithPolicy("denied " + token); got != "denied "+Marker {
			t.Error("credential was not fully masked at the end of the field")
		}
	}
}

func TestMatcherPolicyReplacementAllocationBudget(t *testing.T) {
	m := New("aaaaaaaa")
	input := strings.Repeat("a", 8<<20)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := m.ReplaceWithPolicy(input)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("8 MiB repeated atomic policy diagnostic: %d allocated bytes", allocated)
	if got != Marker {
		t.Fatal("atomic policy replacement lost the overlapping literal union")
	}
	if allocated >= 64<<20 {
		t.Fatalf("atomic policy replacement exceeds capture budget: %d", allocated)
	}
}
