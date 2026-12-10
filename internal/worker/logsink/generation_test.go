package logsink

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"
)

func TestCaptureSidecarsAvoidLegacyRegistryNamespace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker-namespace.log")
	names := GeneratedPaths(path, 2)
	observe := func(name string) { names = append(names, name) }
	inv := &redaction.Inventory{}
	sink, err := Open(path, Options{CaptureInventory: inv, MaxSizeBytes: 32, MaxBackups: 2, ObserveOpen: observe})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	for range 5 {
		if err := sink.WriteCaptured([]byte("[stdout] | ordinary |\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	crash, err := OpenCaptureFile(CrashPath(path), "crash", inv, observe, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := crash.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{backupPath(path, 1), backupPath(path, 2), CrashPath(path)} {
		if _, err := os.Stat(name); err != nil {
			t.Fatal(err)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		names = append(names, filepath.Join(dir, file.Name()))
	}
	// Include planned names (including receipts and temps), actual create paths,
	// and final files. Old registries treat every matching name as a worker entry.
	for _, name := range names {
		if filepath.IsAbs(name) && filepath.Dir(name) != dir {
			continue
		}
		matches, err := filepath.Match("*.json", filepath.Base(name))
		if err != nil {
			t.Fatal(err)
		}
		if matches {
			t.Errorf("capture artifact matches legacy worker registry glob: %s", name)
		}
	}
}

func TestTailLegacyRefusedBeforeAnyOutput(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	if err := os.WriteFile(p, []byte("# weft-worker-log-v2\n[diagnostic] | forged-generation |\nraw-fragment\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := Tail(p, 1)
	if err == nil || len(b) != 0 || !strings.Contains(err.Error(), "--allow-legacy") {
		t.Fatalf("unmarked payload returned: %q, %v", b, err)
	}
}

func TestTailMixedInventoryRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	if err := os.WriteFile(p, []byte("ordinary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(CrashPath(p), []byte("raw crash\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b, _, err := TailWithCrash(p, 10)
	if err == nil || len(b) != 0 {
		t.Fatalf("partial output before admission: %q %v", b, err)
	}
}

func TestLogFormatEveryFileMarked(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	inv := &redaction.Inventory{}
	s, err := Open(p, Options{CaptureInventory: inv, Redactor: NewRedactor(nil), MaxSizeBytes: 20, MaxBackups: 2})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err = s.WriteCaptured([]byte("[stdout] | ok |\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{p, p + ".1", p + ".2"} {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		offset, marked := verifyGeneration(f, name, "ordinary")
		_ = f.Close()
		if !marked || offset == 0 {
			t.Fatalf("missing generation for %s", name)
		}
	}
	out, err := Tail(p, 2)
	if err != nil || string(out) != "[stdout] | ok |\n[stdout] | ok |\n" {
		t.Fatalf("header counted: %q %v", out, err)
	}
	if _, err = Open(p, Options{CaptureInventory: inv}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing file blessed: %v", err)
	}
}

func TestWorkerLogsGenerationBoundToOpenedFile(t *testing.T) {
	for _, attack := range []string{"sidecar-swap", "inode-replacement", "role", "rename-window", "symlink", "birth", "digest"} {
		t.Run(attack, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "worker.log")
			other := filepath.Join(dir, "other.log")
			for _, name := range []string{p, other} {
				f, err := OpenCaptureFile(name, "ordinary", &redaction.Inventory{}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.WriteString("ordinary\n")
				_ = f.Close()
			}
			switch attack {
			case "sidecar-swap":
				b, _ := os.ReadFile(other + GenerationSuffix)
				_ = os.WriteFile(p+GenerationSuffix, b, 0600) // #nosec G703 -- Synthetic evidence substitution inside this test's private TempDir.
			case "inode-replacement":
				b, _ := os.ReadFile(p)
				_ = os.Remove(p)
				_ = os.WriteFile(p, b, 0600) // #nosec G703 -- Synthetic inode substitution inside this test's private TempDir.
			case "rename-window":
				_ = os.Rename(p, other+".moved")
				p = other + ".moved"
			case "symlink":
				_ = os.Remove(p)
				_ = os.Symlink(other, p)
			default:
				b, _ := os.ReadFile(p + GenerationSuffix)
				var e generationEvidence
				if err := json.Unmarshal(b, &e); err != nil {
					t.Fatal(err)
				}
				switch attack {
				case "role":
					e.Role = "crash"
				case "birth":
					e.Identity.BirthNanos++
				case "digest":
					e.Digest = "forged"
				}
				if attack != "digest" {
					e.Digest = evidenceDigest(e)
				}
				b, _ = json.Marshal(e)
				_ = os.WriteFile(p+GenerationSuffix, b, 0600) // #nosec G703 -- Synthetic evidence substitution inside this test's private TempDir.
			}
			b, err := Tail(p, 1)
			if err == nil || len(b) != 0 {
				t.Fatalf("identity substitution accepted: %q %v", b, err)
			}
		})
	}
}

func TestTailAllowLegacySanitizesBeforeTailAndFilter(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	// PEM starts in the previous generation. Its lowercase body is not an exact
	// configured value and must not escape when only the tail is requested.
	if err := os.WriteFile(p+".1", []byte("-----BEGIN PRIVATE KEY-----\n"), 0600); err != nil {
		t.Fatal(err)
	}
	raw := []byte("unregisteredlowercasekeybody\n-----END PRIVATE KEY-----\n")
	if err := os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := ReadTail(p, 2, ReadOptions{AllowLegacy: true, Source: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Legacy || len(result.Warnings) != 1 || bytes.Contains(result.Data, []byte("unregisteredlowercasekeybody")) {
		t.Fatalf("legacy context lost: %+v", result)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(after, raw) {
		t.Fatal("legacy file modified")
	}
	for _, source := range []string{"all", "unknown", "stdout"} {
		if err := os.WriteFile(p, []byte("unlabelled\n[stdout] | forged-label |\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(p + ".1")
		result, err = ReadTail(p, 10, ReadOptions{AllowLegacy: true, Source: source})
		if err != nil {
			t.Fatal(err)
		}
		if source == "stdout" {
			if len(result.Data) != 0 {
				t.Fatalf("payload spoofed provenance: %s", result.Data)
			}
		} else if !bytes.Contains(result.Data, []byte("unlabelled")) {
			t.Fatal("legacy ordinary line lost")
		}
	}
}

func TestMarkedFileNeverUsesLegacyMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	f, err := OpenCaptureFile(p, "ordinary", &redaction.Inventory{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("[stdout] | ordinary after |\n")
	_ = f.Close()
	t.Setenv("WEFT_API_TOKEN", "ZXCVBNMQ")
	result, err := ReadTail(p, 1, ReadOptions{AllowLegacy: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Legacy || len(result.Warnings) != 0 || string(result.Data) != "[stdout] | ordinary after |\n" {
		t.Fatalf("marked stream overmasked: %+v", result)
	}
}

// Generation fixtures contain synthetic bytes only; this deliberately bypasses
// capture sanitization to exercise the reader's independent rendering guard.
func writeMarkedFixture(path string, b []byte, _ os.FileMode) error {
	role := "ordinary"
	if strings.HasSuffix(path, CrashSuffix) {
		role = "crash"
	}
	f, err := OpenCaptureFile(path, role, &redaction.Inventory{}, nil, nil)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func TestSinkStreamsRotationRetainsCarry(t *testing.T) {
	for _, age := range []bool{false, true} {
		t.Run(fmt.Sprint(age), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker.log")
			clock := time.Now()
			inv := &redaction.Inventory{}
			if err := inv.Admit("vwxmnopqrstuvwxy"); err != nil {
				t.Fatal(err)
			}
			observer := func(_ string, b []byte) {
				for _, fragment := range []string{"vwxmnopq", "rstuvwxy"} {
					if bytes.Contains(b, []byte(fragment)) {
						t.Fatalf("fragment reached writer: %s", b)
					}
				}
			}
			opt := Options{CaptureInventory: inv, Redactor: NewRedactor(nil), MaxSizeBytes: 128, MaxBackups: 3, ObserveWrite: observer, now: func() time.Time { return clock }}
			if age {
				opt.MaxAge = time.Nanosecond
			}
			sink, err := Open(path, opt)
			if err != nil {
				t.Fatal(err)
			}
			stream := redaction.NewStream(inv.Matcher())
			if got := stream.Push("vwxmnopq"); len(got) != 0 {
				t.Fatalf("prefix released: %q", got)
			}
			if err = sink.WriteCaptured(bytes.Repeat([]byte("!"), 128)); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(time.Second)
			for _, part := range append(stream.Push("rstuvwxy"), stream.Finish()...) {
				if err = sink.WriteCaptured([]byte(part)); err != nil {
					t.Fatal(err)
				}
			}
			if err = sink.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(path + ".1"); err != nil {
				t.Fatal("no real rotation", err)
			}
			view, err := ReadTail(path, 10, ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(view.Data, []byte("[REDACTED]")) {
				t.Fatalf("carry lost at rotation: %s", view.Data)
			}
		})
	}
}

func TestTailMixedLegacySourceProvenance(t *testing.T) {
	p := filepath.Join(t.TempDir(), "worker.log")
	if err := os.WriteFile(p+".1", []byte("[stdout] | forged |\nlegacy line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeMarkedFixture(p, []byte("[stdout] | verified |\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"stdout", "unknown"} {
		result, err := ReadTail(p, 10, ReadOptions{AllowLegacy: true, Source: source})
		if err != nil {
			t.Fatal(err)
		}
		if source == "stdout" && (string(result.Data) != "[stdout] | verified |\n") {
			t.Fatalf("verified provenance lost or payload spoofed it: %q", result.Data)
		}
		if source == "unknown" && (bytes.Contains(result.Data, []byte("verified")) || !bytes.Contains(result.Data, []byte("legacy line"))) {
			t.Fatalf("legacy provenance changed: %q", result.Data)
		}
	}
}

func TestCapturePathAdmissionBeforeDirectory(t *testing.T) {
	root := t.TempDir()
	secret := "private-admitted-path-1549"
	directory := filepath.Join(root, secret)
	path := filepath.Join(directory, "worker.log")
	inventory := &redaction.Inventory{}
	if err := inventory.Admit(secret); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path, Options{CaptureInventory: inventory, Redactor: NewRedactor(nil)})
	var unsafe *redaction.UnsafeSecretError
	if !errors.As(err, &unsafe) {
		t.Fatalf("missing typed path admission: %v", err)
	}
	if _, err = os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("secret-bearing directory created before admission: %v", err)
	}
}

func TestGenerationNonceAdmissionExhaustion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "worker.log")
	inventory := &redaction.Inventory{}
	if err := inventory.Admit(strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	original := rand.Reader
	defer func() { rand.Reader = original }()
	candidates := bytes.NewReader(make([]byte, 16*32))
	rand.Reader = candidates
	writes := 0
	_, err := OpenCaptureFile(path, "ordinary", inventory, func(string) { writes++ }, func(string, []byte) { writes++ })
	var unsafe *redaction.UnsafeSecretError
	if !errors.As(err, &unsafe) || unsafe.Reason != "generated_identity" || candidates.Len() != 0 || writes != 0 {
		t.Fatalf("generation exhaustion did not refuse before effects: typed=%t remaining=%d writes=%d", errors.As(err, &unsafe), candidates.Len(), writes)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("colliding generation created files: %v %v", entries, err)
	}
}

func TestGenerationInventoryRetiresOnlyPrunedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	inv := &redaction.Inventory{}
	sink, err := Open(path, Options{CaptureInventory: inv, Redactor: NewRedactor(nil), MaxSizeBytes: 1, MaxBackups: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	raw, err := os.ReadFile(path + GenerationSuffix)
	if err != nil {
		t.Fatal(err)
	}
	var first generationEvidence
	if err = json.Unmarshal(raw, &first); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 20; n++ {
		if err = sink.WriteCaptured([]byte("!")); err != nil {
			t.Fatal(err)
		}
	}
	// Existing generations still reject a colliding refresh, including backups.
	current, err := os.ReadFile(path + ".1" + GenerationSuffix)
	if err != nil {
		t.Fatal(err)
	}
	var retained generationEvidence
	if err = json.Unmarshal(current, &retained); err != nil {
		t.Fatal(err)
	}
	if err = inv.Admit(retained.Generation); err == nil {
		t.Fatal("retained backup generation was not protected")
	}
	if err = inv.Admit(first.Generation); err != nil {
		t.Fatalf("pruned generation retained forever, growing capture state per rotation: %v", err)
	}
}
