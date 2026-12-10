package redaction

import (
	"reflect"
	"strings"
	"testing"
)

func TestNilMatcher(t *testing.T) {
	var m *Matcher
	const input = "ordinary diagnostics"
	if got := m.Intervals([]byte(input)); len(got) != 0 {
		t.Fatalf("nil matcher intervals: %v", got)
	}
	if got := m.Replace(input); got != input {
		t.Fatalf("nil matcher replacement: %q", got)
	}
	s := NewStream(m)
	if got := append(s.Push(input), s.Finish()...); !reflect.DeepEqual(got, []string{input}) {
		t.Fatalf("nil matcher stream: %q", got)
	}
}

func TestStreamRecords(t *testing.T) {
	cases := []struct {
		name                 string
		secrets, input, want []string
	}{
		{"ordinary", []string{"abcdefghij"}, []string{"hello world", "", "next line"}, []string{"hello world", "", "next line"}},
		{"split", []string{"abcdefghij"}, []string{"pre abcde", "fghij post"}, []string{"pre " + Marker, Marker + " post"}},
		{"mismatch", []string{"abcdefghij"}, []string{"pre abcde", "X post"}, []string{"pre abcde", "X post"}},
		{"end masks short prefix", []string{"abcdefghij"}, []string{"ordinary a"}, []string{"ordinary " + Marker}},
		{"three records", []string{"abcdefghij"}, []string{"abc", "def", "ghij!"}, []string{Marker, Marker, Marker + "!"}},
		{"prefix secrets", []string{"abcdefgh", "abcdefghijkl"}, []string{"abcdefgh", "ijkl!"}, []string{Marker, Marker + "!"}},
		{"overlap continuation", []string{"abcdefghij", "fghijklmno"}, []string{"abcdefghij", "klmno!"}, []string{Marker, Marker + "!"}},
		{"self overlap", []string{"abab-abab"}, []string{"abab-abab", "-abab!"}, []string{Marker, Marker + "!"}},
		{"empty while pending", []string{"abcdefghij"}, []string{"abcde", "", "", "fghij"}, []string{Marker, "", "", Marker}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStream(New(tc.secrets...))
			var got []string
			for _, input := range tc.input {
				got = append(got, s.Push(input)...)
			}
			got = append(got, s.Finish()...)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("records=%q want=%q", got, tc.want)
			}
			if again := s.Finish(); len(again) != 0 {
				t.Fatalf("finish repeated output: %q", again)
			}
		})
	}
}

func TestStreamFinishField(t *testing.T) {
	const secret = "d7b2c490d169a57f"
	matcher := New(secret, "k4c8609f2a73b15d", "12345678", "vwxmnopqrstuvwxy")
	for _, tc := range []struct {
		name   string
		finish func(*Stream) []string
		want   string
	}{
		{"Finish", (*Stream).Finish, "executor registere" + Marker},
		{"FinishField", (*Stream).FinishField, "executor registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStream(matcher)
			got := strings.Join(append(s.Push("executor registered"), tc.finish(s)...), "")
			if got != tc.want {
				t.Errorf("trailing first byte: got %q, want %q", got, tc.want)
			}
			s = NewStream(matcher)
			if got := strings.Join(append(s.Push(secret), tc.finish(s)...), ""); got != Marker {
				t.Error("whole secret was not masked")
			}
		})
	}
	t.Run("prefixes", func(t *testing.T) {
		for _, tc := range []struct {
			input, want string
		}{
			{"executing task", "executing task"},
			{"1234", Marker},
			{"vwxmnopq", Marker},
			{"wordvwxmnopq", "word" + Marker},
		} {
			s := NewStream(matcher)
			if got := strings.Join(append(s.Push(tc.input), s.FinishField()...), ""); got != tc.want {
				t.Errorf("field %q: got %q, want %q", tc.input, got, tc.want)
			}
		}
	})
	t.Run("reused stream", func(t *testing.T) {
		s := NewStream(matcher)
		if got := strings.Join(append(s.Push("abc"), s.FinishField()...), ""); got != "abc" {
			t.Errorf("first field: got %q, want abc", got)
		}
		if got := strings.Join(append(s.Push("1234"), s.FinishField()...), ""); got != Marker {
			t.Errorf("second field: got %q, want %q", got, Marker)
		}
	})
	t.Run("SharedFragments", func(t *testing.T) {
		for start := 0; start+MinEnvValueLen <= len(secret); start++ {
			fragment := secret[start : start+MinEnvValueLen]
			s := NewStreamWithOptions(matcher, StreamOptions{Mode: SharedFragments})
			got := strings.Join(append(s.Push("!"+fragment+"!"), s.FinishField()...), "")
			if got != "!"+Marker+"!" {
				t.Errorf("secret window at offset %d was not masked in place", start)
			}
		}
	})
}

func TestReplaceShortSecrets(t *testing.T) {
	m := New("i", "in", "abcdefgh")
	const input = "time in_progress implementing invalid_params invalid-params éin token=i key: 'in',/in\n[in] xabcdefghy i."
	want := "time in_progress implementing invalid_params invalid-params éin token=" + Marker +
		" key: '" + Marker + "',/" + Marker + "\n[" + Marker + "] x" + Marker + "y " + Marker + "."
	for name, replace := range map[string]func(string) string{"Replace": m.Replace, "ReplaceWithPolicy": m.ReplaceWithPolicy} {
		t.Run(name, func(t *testing.T) {
			if got := replace(input); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestStreamShortSecrets(t *testing.T) {
	cases := []struct {
		name        string
		input, want []string
		held        int
	}{
		{"right boundary arrives later", []string{"token=i", "n", "\n"}, []string{"token=" + Marker, Marker, "\n"}, 2},
		{"complete at EOF", []string{"token=in"}, []string{"token=" + Marker}, 1},
		{"single byte at EOF", []string{"token=i"}, []string{"token=" + Marker}, 1},
		{"partial at EOF", []string{"token=a"}, []string{"token=a"}, 1},
		{"right continuation", []string{"in", "_progress"}, []string{"in", "_progress"}, 1},
		{"left continuation", []string{"implement", "in", "g"}, []string{"implement", "in", "g"}, 0},
		{"ordinary chunk tail", []string{"ti", "me"}, []string{"ti", "me"}, 0},
		{"space and punctuation", []string{"note=i", ", other=in", "/done"}, []string{"note=" + Marker, ", other=" + Marker, "/done"}, 1},
	}
	for _, mode := range []struct {
		name string
		mode Mode
	}{{"exact", Exact}, {"shared", SharedFragments}} {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				s := NewStreamWithOptions(New("i", "in", "ab"), StreamOptions{Mode: mode.mode})
				var got []string
				for n, input := range tc.input {
					out := s.Push(input)
					if n < tc.held && len(out) != 0 {
						t.Fatalf("released records without the right boundary: %q", out)
					}
					got = append(got, out...)
				}
				got = append(got, s.Finish()...)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("records=%q want=%q", got, tc.want)
				}
			})
		}
	}
}

func TestShortSecretBoundariesAtScanWindows(t *testing.T) {
	m := New("in")
	for _, width := range []int{1024, 32 << 10} {
		// Check both sides of the generated-validation and stream scan boundaries.
		for _, start := range []int{width - 2, width - 1, width} {
			ordinary := strings.Repeat("x", start) + "invalid"
			if err := ValidateGenerated(m, ordinary); err != nil {
				t.Fatalf("false token boundary at %d: %v", width, err)
			}
			prefix := strings.Repeat("x", start-1) + "="
			if got, want := m.Replace(prefix+"in/"+ordinary), prefix+Marker+"/"+ordinary; got != want {
				t.Fatalf("token boundary mishandled at %d", width)
			}
		}
	}
}

func TestStreamEveryByteSplit(t *testing.T) {
	for _, secret := range []string{"abcdefghij", "秘密🙂credential", "abab-abab", strings.Repeat("q", 1000) + "!"} {
		for cut := 1; cut < len(secret); cut++ {
			s := NewStream(New(secret))
			if got := s.Push(secret[:cut]); len(got) != 0 {
				t.Fatalf("first fragment emitted at %d: %q", cut, got)
			}
			got := append(s.Push(secret[cut:]), s.Finish()...)
			if !reflect.DeepEqual(got, []string{Marker, Marker}) {
				t.Fatalf("split %d: %q", cut, got)
			}
		}
	}
}

func TestStreamCarryBound(t *testing.T) {
	const secret = "abab-abab"
	s := NewStream(New(secret))
	for i := 0; i < 10000; i++ {
		_ = s.Push("abab-")
		if len(s.raw) >= len(secret) || len(s.records) > len(secret) {
			t.Fatal("unbounded raw carry or record metadata")
		}
	}
	_ = s.Finish()
	s = NewStream(New(secret))
	_ = s.Push("aba")
	for i := 0; i < 10000; i++ {
		_ = s.Push("")
	}
	if len(s.records) != 1 {
		t.Fatal("empty records grew metadata")
	}
	if got := s.Finish(); len(got) != 10001 {
		t.Fatal("lost empty records")
	}
}

func TestEnvValuesUnion(t *testing.T) {
	env := []string{"weft_api_token=parent-credential", "WEFT_API_TOKEN=child-credential", "WEFT_LEASE_ROOT_AUTH=lease-root-secret", `WEFT_WORKER_CREDENTIAL={"access_token":"access-secret","refresh_token":"refresh-secret"}`, "WEFT_TENANT_ID=x"}
	values := EnvValues(env)
	for _, want := range []string{"parent-credential", "child-credential", "lease-root-secret", "access-secret", "refresh-secret"} {
		found := false
		for _, v := range values {
			if v == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing %s", want)
		}
	}
	if _, err := Environment(env); err == nil {
		t.Fatal("short candidate must cause typed refusal, never be silently ignored")
	}
}
