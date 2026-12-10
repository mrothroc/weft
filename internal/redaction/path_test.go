package redaction

import (
	"os"
	"strings"
	"testing"
)

func TestDiagnosticForeignPaths(t *testing.T) {
	emptyDiagnosticInventory(t)
	for _, path := range []string{
		"/srv/private-client/opaque-login.gitconfig",
		`C:\private-client\opaque-login.gitconfig`,
		`\\server\private-client\opaque-login.gitconfig`,
		"file:///srv/private-client/opaque-login.gitconfig",
		`"/srv/private client/opaque-login.gitconfig"`,
		`\"/srv/private client/opaque-login.gitconfig\"`,
		"file:/srv/private-client/opaque-login.gitconfig",
		"filename:/srv/private-client/opaque-login.gitconfig",
		"/srv/private-client/config=/foreign/opaque-login.gitconfig",
	} {
		got := SanitizeDiagnosticForPublication("fatal: bad config file "+path+" at line 7; causal-marker", nil)
		if strings.Contains(got, "private") || strings.Contains(got, "opaque-login") || !strings.Contains(got, "<path>") || !strings.Contains(got, "line 7; causal-marker") {
			t.Fatalf("foreign filename escaped or cause lost: %q", got)
		}
	}
}

func TestDiagnosticNativeConfigFilenameWithSpaces(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := "fatal: bad config line 7 in file /srv/private client/opaque-login.gitconfig\n"
	got := SanitizeDiagnosticForPublication(input, nil)
	if strings.Contains(got, "private") || strings.Contains(got, "opaque-login") || !strings.Contains(got, "bad config line 7 in file <path>") {
		t.Fatalf("native filename field escaped: %q", got)
	}
}

func TestDiagnosticTrustedRootsAndStrictCache(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := "fatal: bad config file /repo/A/private-client/opaque.gitconfig line 7 causal-marker"
	if got := SanitizeDiagnosticWithRoots(input, []string{"/repo/A"}); got != input {
		t.Fatalf("explicit clean root was not preserved: %q", got)
	}
	aliased := SanitizeDiagnosticForPublication(input, []string{"/repo/A"})
	if !strings.Contains(aliased, "<root>/private-client/opaque.gitconfig") || strings.Contains(aliased, "/repo/A") {
		t.Fatalf("publication alias: %q", aliased)
	}
	if got := SanitizeDiagnosticForPublication(aliased, []string{"/repo/A"}); got != aliased {
		t.Fatalf("direct alias not stable: %q", got)
	}
	for _, original := range []string{input, aliased} {
		got := SanitizeDiagnosticForCache(original)
		if !strings.Contains(got, "<path>") || !strings.Contains(got, "causal-marker") || strings.Contains(got, "private-client") || strings.Contains(got, "opaque.gitconfig") || strings.Contains(got, "<root>") {
			t.Fatalf("strict cache retained path provenance: %q", got)
		}
	}
	for _, root := range []string{"/", ".", "repo/A", "/repo/A/..", "/repo/A/"} {
		if got := SanitizeDiagnosticWithRoots(input, []string{root}); strings.Contains(got, "opaque.gitconfig") {
			t.Fatalf("invalid root authorized private path: root=%q result=%q", root, got)
		}
	}
	for _, path := range []string{"/repo/AB/private-client/file", "/repo/A/../B/private-client/file", "file:///repo/A/private-client/file", "user@host:/repo/A/private-client/file"} {
		if got := SanitizeDiagnosticForPublication(path, []string{"/repo/A"}); strings.Contains(got, "private-client") {
			t.Fatalf("path escaped containment: %q => %q", path, got)
		}
	}
}

func TestDiagnosticPathMasksDoNotReleaseCredential(t *testing.T) {
	stream := NewStreamWithOptions(New("private-client"), StreamOptions{Patterns: true, Paths: true, TrustedRoots: []string{"/repo/A"}, RootAliases: true})
	got := strings.Join(append(stream.Push("/repo/A/private-client/config\n"), stream.Finish()...), "")
	if strings.Contains(got, "private-client") || !strings.Contains(got, Marker) {
		t.Fatalf("path rendering defeated existing credential mask: %q", got)
	}
}

func TestDiagnosticWindowsKnownRoot(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := `C:\repo\project\safe.gitconfig`
	if got := SanitizeDiagnosticWithRoots(input, []string{`C:\repo\project`}); got != input {
		t.Fatalf("canonical drive-root exception lost: %q", got)
	}
}

func TestDiagnosticChunkedCredentialAndPath(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := "ssh: opaque@login@host: Permission denied (publickey). bad config /srv/private-client/opaque.gitconfig at line 7\n"
	for at := 0; at <= len(input); at++ {
		stream := pathDiagnosticStream(t)
		got := strings.Join(append(append(stream.Push(input[:at]), stream.Push(input[at:])...), stream.Finish()...), "")
		if strings.Contains(got, "opaque") || strings.Contains(got, "private-client") || !strings.Contains(got, "Permission denied (publickey)") || !strings.Contains(got, "line 7") {
			t.Fatalf("split %d released a field or lost attribution: %q", at, got)
		}
	}
}

func TestDiagnosticRootAliasAcrossRecords(t *testing.T) {
	input := "/repo/project/safe.txt\n"
	for at := 0; at <= len(input); at++ {
		stream := NewStreamWithOptions(New(), StreamOptions{Patterns: true, Paths: true, TrustedRoots: []string{"/repo/project"}, RootAliases: true})
		got := strings.Join(append(append(stream.Push(input[:at]), stream.Push(input[at:])...), stream.Finish()...), "")
		if got != "<root>/safe.txt\n" {
			t.Fatalf("root alias split %d: %q", at, got)
		}
	}
}

func TestDiagnosticFilenameTerminators(t *testing.T) {
	emptyDiagnosticInventory(t)
	for _, suffix := range []string{" line 7 causal-marker", ", line 7 causal-marker", ": line 7 causal-marker", " at line 7 causal-marker"} {
		t.Run(suffix, func(t *testing.T) {
			input := "fatal: bad config file /srv/private client/opaque.gitconfig" + suffix
			want := "fatal: bad config file <path>" + suffix
			for _, sanitize := range []func(string) string{func(text string) string { return SanitizeDiagnosticForPublication(text, nil) }, SanitizeDiagnosticForCache} {
				if got := sanitize(input); got != want {
					t.Fatalf("filename terminator %q: %q != %q", suffix, got, want)
				}
			}
		})
	}
	for _, prefix := range []string{"fatal: bad config line 7 in file ", "fatal: bad config file line 7 in "} {
		for _, filename := range []string{"/srv/private client/opaque.gitconfig", `"/srv/private client/opaque.gitconfig"`} {
			input := prefix + filename + "\n"
			got := SanitizeDiagnosticForCache(input)
			if strings.Contains(got, "private") || strings.Contains(got, "opaque") || !strings.Contains(got, "line 7") || !strings.Contains(got, "<path>") {
				t.Fatalf("config format: %q => %q", input, got)
			}
		}
	}
	for _, filename := range []string{"/srv/private line 7.gitconfig", "/srv/private line 7/opaque.gitconfig", "/srv/private,component/opaque.gitconfig"} {
		input := "fatal: bad config file " + filename + ": line 9 causal-marker"
		if got := SanitizeDiagnosticForCache(input); got != "fatal: bad config file <path>: line 9 causal-marker" {
			t.Fatalf("ambiguous filename was not masked conservatively: %q", got)
		}
	}
}

func TestDiagnosticFilenameTerminatorAfterBoundedFlush(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := "fatal: bad config file /srv/" + strings.Repeat("private-component/", PolicyWindow/8) + "opaque.gitconfig, line 7 causal-marker\n"
	stream := pathDiagnosticStream(t)
	got := strings.Join(append(stream.Push(input), stream.Finish()...), "")
	if strings.Contains(got, "private-component") || strings.Contains(got, "opaque.gitconfig") || !strings.HasSuffix(got, ", line 7 causal-marker\n") {
		t.Fatalf("bounded filename continuation lost its terminator: %q", got)
	}
}

func pathDiagnosticStream(t *testing.T) *Stream {
	t.Helper()
	matcher, err := Environment(os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	return NewStreamWithOptions(matcher, StreamOptions{Mode: SharedFragments, Patterns: true, Paths: true})
}
