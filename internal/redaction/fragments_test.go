package redaction

import (
	"bytes"
	"strings"
	"testing"
)

const incidentLine = "transition in_progress -> implementing failed at time 02:46Z: 401 API key expired"
const incidentKey = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZq2m4n6r8"

func TestDiagnosticIncidentLineReadable(t *testing.T) {
	emptyDiagnosticInventory(t)
	t.Setenv("WEFT_API_TOKEN", incidentKey)
	middle := incidentKey[19 : 19+MinEnvValueLen]
	text := incidentLine + "\n" + incidentKey + "\n" + middle + "\n"
	for name, sanitize := range map[string]func(string) string{
		"diagnostic":  SanitizeDiagnostic,
		"roots":       func(v string) string { return SanitizeDiagnosticWithRoots(v, nil) },
		"publication": func(v string) string { return SanitizeDiagnosticForPublication(v, nil) },
		"cache":       SanitizeDiagnosticForCache,
		"stream": func(v string) string {
			s, err := NewDiagnosticStream()
			if err != nil {
				t.Fatal(err)
			}
			return streamText(s, v[:17], v[17:])
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := sanitize(text)
			if strings.Contains(got, middle) || !strings.Contains(got, Marker) {
				t.Fatal("missing credential mask")
			}
			if !strings.Contains(got, incidentLine) {
				t.Fatalf("incident line lost: %q", got)
			}
		})
	}
}

func TestSharedFragmentMaskLiteralUnion(t *testing.T) {
	for _, secret := range []string{incidentKey, "aaaaaaaaaaaa", "ab\ncd\xffefghijkl"} {
		k := MinEnvValueLen
		raw := incidentLine + "\n!" + secret[1:1+k] + "!" + secret[:k-1] + "!" + secret + "!\n"
		for at := range len(raw) + 1 {
			checkFragmentSchedule(t, secret, raw, []int{at, len(raw) - at})
		}
	}
	raw := strings.Repeat("!", (32<<10)-3) + incidentKey + "!\n"
	checkFragmentSchedule(t, incidentKey, raw, []int{len(raw)})
}

func FuzzSharedFragmentsInterleaving(f *testing.F) {
	f.Add([]byte(incidentKey), []byte{3, 1, 7, 8, 18, 2}, []byte("!foreign!"), []byte{0})
	f.Add([]byte("aaaaaaazaaaaaaaaaaaa"), []byte{8, 7, 12}, []byte{0xff, '\n'}, []byte{5, 2})
	f.Fuzz(func(t *testing.T, secret, writes, foreign, reads []byte) {
		k := MinEnvValueLen
		if len(secret) < k || len(secret) > 128 || len(writes) > 128 || len(foreign) > 64 || len(reads) > 128 {
			t.Skip()
		}
		var merged strings.Builder
		merged.WriteString(incidentLine)
		merged.WriteByte('\n')
		remaining := secret
		for _, size := range writes {
			n := min(int(size)%(2*k)+1, len(remaining))
			merged.Write(remaining[:n])
			merged.Write(foreign)
			remaining = remaining[n:]
			if len(remaining) == 0 {
				break
			}
		}
		merged.Write(remaining)
		merged.WriteString(strings.Repeat("!", k))
		raw := merged.String()
		var chunks []int
		for i, pos := 0, 0; pos < len(raw); i++ {
			n := len(raw) - pos
			if len(reads) != 0 {
				n = min(n, 1+int(reads[i%len(reads)])%(2*k))
			}
			chunks = append(chunks, n)
			pos += n
		}
		checkFragmentSchedule(t, string(secret), raw, chunks)
	})
}

func checkFragmentSchedule(t *testing.T, secret, raw string, chunks []int) {
	t.Helper()
	k := MinEnvValueLen
	mask := make([]bool, len(raw))
	for offset := 0; offset+k <= len(secret); offset++ {
		gram := secret[offset : offset+k]
		for start := 0; start+k <= len(raw); {
			found := strings.Index(raw[start:], gram)
			if found < 0 {
				break
			}
			start += found
			for i := start; i < start+k; i++ {
				mask[i] = true
			}
			start++
		}
		for n := 1; n < k && n <= len(raw); n++ {
			if strings.HasSuffix(raw, gram[:n]) {
				for i := len(raw) - n; i < len(raw); i++ {
					mask[i] = true
				}
			}
		}
	}

	s := NewStreamWithOptions(New(secret), StreamOptions{Mode: SharedFragments})
	var got, want []string
	for pos, i := 0, 0; i < len(chunks); i++ {
		end := pos + chunks[i]
		got = append(got, s.Push(raw[pos:end])...)
		if len(s.raw) >= k {
			t.Fatalf("retained %d undecided literal bytes, floor is %d", len(s.raw), k)
		}
		var out bytes.Buffer
		for n := pos; n < end; n++ {
			if !mask[n] {
				out.WriteByte(raw[n])
			} else if n == pos || !mask[n-1] {
				out.WriteString(Marker)
			}
		}
		want = append(want, out.String())
		pos = end
	}
	got = append(got, s.Finish()...)
	if len(got) != len(want) {
		t.Fatalf("record count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("record %d differs from positional fragment oracle (got %d bytes, want %d)", i, len(got[i]), len(want[i]))
		}
	}
}

func TestSharedFragmentMatcherRefreshPreservesWindows(t *testing.T) {
	var inventory Inventory
	const oldKey = "admitted-FIRST-vintage"
	const newKey = "admitted-SECOND-vintage"
	if err := inventory.Admit(oldKey); err != nil {
		t.Fatal(err)
	}
	s := NewStreamWithOptions(inventory.Matcher(), StreamOptions{Mode: SharedFragments, Patterns: true})
	oldWindow := oldKey[9 : 9+MinEnvValueLen]
	newWindow := newKey[9 : 9+MinEnvValueLen]
	if ready := s.Push("before !" + oldWindow + "! and !" + newWindow + "! after"); len(ready) != 0 {
		t.Fatal("fixture requires unpublished policy carry")
	}
	if err := inventory.Admit(newKey); err != nil {
		t.Fatal(err)
	}
	s.UpdateMatcher(inventory.Matcher())
	got := streamText(s, "\n")
	want := "before !" + Marker + "! and !" + Marker + "! after\n"
	if got != want {
		t.Fatalf("admission did not update retained bytes: %q", got)
	}
}
