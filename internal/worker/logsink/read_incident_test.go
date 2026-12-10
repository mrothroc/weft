package logsink

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/redaction"
)

func TestWorkerLogReadIncidentLineReadable(t *testing.T) {
	const line = "transition in_progress -> implementing failed at time 02:46Z: 401 API key expired"
	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZq2m4n6r8"
	for _, name := range redaction.EnvKeys() {
		t.Setenv(name, "")
	}
	t.Setenv("WEFT_API_TOKEN", key)
	middle := key[19 : 19+redaction.MinEnvValueLen]
	for _, kind := range []string{"legacy_ordinary", "legacy_crash", "mixed_generations", "verified_only"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker.log")
			data := line + "\n" + key + "\n" + middle + "\n"
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "legacy_ordinary":
				write(path+".1", line+"\n"+middle[:3])
				write(path, middle[3:]+"\n"+key+"\n")
			case "legacy_crash":
				write(path, "ordinary\n")
				pad := (32 << 10) - 3 - len(line) - 1
				write(CrashPath(path), line+"\n"+strings.Repeat("!", pad)+middle+"\n"+key+"\n")
			case "mixed_generations":
				write(path+".1", data)
				if err := writeMarkedFixture(path, []byte("[stdout] | "+line+" |\n[stdout] | "+middle+" |\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "verified_only":
				if err := writeMarkedFixture(path, []byte("[stdout] | "+data+" |\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ReadTail(path, 12, ReadOptions{AllowLegacy: true})
			if err != nil {
				t.Fatal(err)
			}
			got := string(result.Data)
			if !strings.Contains(got, line) {
				t.Fatalf("incident line lost in %s", kind)
			}
			if strings.Contains(got, key) || !strings.Contains(got, redaction.Marker) {
				t.Fatal("missing whole credential mask")
			}
			if strings.Contains(got, middle) != (kind == "mixed_generations" || kind == "verified_only") {
				t.Fatal("incorrect fragment treatment")
			}
			if result.Legacy != (kind != "verified_only") || result.Legacy != (len(result.Warnings) != 0) {
				t.Fatal("incorrect legacy selection or warning")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatal("reader changed ordinary file")
			}
		})
	}
}
