//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

// The old Sink's rotation is what forges the generation marker. Its output for
// the payload below is kept as golden bytes in testdata (see PROVENANCE.md), so
// the test needs neither the old code nor repository history.
func TestWorkerLogsOldCollectorMarkerForgery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	// The golden names avoid the repository's *.log ignore rule; the reader
	// sees them under the collector's own names.
	for golden, name := range map[string]string{"active.golden": path, "rotated.golden": path + ".1"} {
		data, err := hardeningReadFile(filepath.Join("testdata", "old-collector-0934e0bbd", golden))
		if err != nil {
			t.Fatal(err)
		}
		if err := hardeningWriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("# weft-worker-log-v2\n")) || !bytes.Contains(raw, []byte("ZXCVBNMA")) || !bytes.Contains(raw, []byte("SDFGHJKL")) {
		t.Fatalf("fixture did not reproduce rotated forgery: %s", raw)
	}
	if _, err = os.Stat(path + ".1"); err != nil {
		t.Fatal("old collector did not rotate", err)
	}
	// No canary is configured in this reader: refusal cannot be attributed to a
	// downstream mask. Request a tail entirely inside the forged active file.
	output, err := logsink.Tail(path, 3)
	var legacy *logsink.LegacyWorkerLogError
	if !errors.As(err, &legacy) || len(output) != 0 {
		t.Fatalf("forged generation accepted; raw fragments returned=%q error=%v", output, err)
	}
	t.Setenv("WEFT_API_TOKEN", "ZXCVBNMASDFGHJKL")
	result, err := logsink.ReadTail(path, 3, logsink.ReadOptions{AllowLegacy: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Warnings) != 1 || bytes.Contains(result.Data, []byte("ZXCVBNMA")) || bytes.Contains(result.Data, []byte("SDFGHJKL")) {
		t.Fatalf("unsafe opt-in: %+v", result)
	}
}

func TestWorkerLogsLegacyWarningBeforeOutput(t *testing.T) {
	if freshWorkerLogReaderProbe(t, "WEFT_LEGACY_WARNING_PROBE", "TestWorkerLogsLegacyWarningBeforeOutput") {
		return
	}
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := runtimeLayoutForTest(t, home).Workers()
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "legacy.log")
	raw := []byte("unlabelled ordinary\n[stdout] | spoofed |\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.Flags().Bool("allow-legacy", false, "")
	cmd.Flags().String("source", "", "")
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := runWorkerLogs(cmd, "legacy", 10, testRuntimeInputs())
	var legacy *logsink.LegacyWorkerLogError
	if !errors.As(err, &legacy) || out.Len() != 0 {
		t.Fatalf("default must refuse before output: %q %v", &out, err)
	}
	if err = cmd.Flags().Set("allow-legacy", "true"); err != nil {
		t.Fatal(err)
	}
	if err = runWorkerLogs(cmd, "legacy", 10, testRuntimeInputs()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), logsink.LegacyWarning+"\n") || !strings.Contains(out.String(), "unlabelled ordinary") {
		t.Fatalf("warning not first: %q", &out)
	}
	for _, source := range []string{"unknown", "stdout"} {
		out.Reset()
		if err = cmd.Flags().Set("source", source); err != nil {
			t.Fatal(err)
		}
		if err = runWorkerLogs(cmd, "legacy", 10, testRuntimeInputs()); err != nil {
			t.Fatal(err)
		}
		if source == "unknown" && !strings.Contains(out.String(), "unlabelled ordinary") {
			t.Fatal("unlabelled line lost")
		}
		if source == "stdout" && out.String() != logsink.LegacyWarning+"\n" {
			t.Fatalf("payload forged label: %q", &out)
		}
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(raw, after) {
		t.Fatal("legacy file changed")
	}
	// A warning write failure must prevent stdout, including pipe-style callers.
	cmd.SetErr(failingLogWarning{})
	out.Reset()
	cmd.SetOut(&out)
	if err = runWorkerLogs(cmd, "legacy", 10, testRuntimeInputs()); err == nil || out.Len() != 0 {
		t.Fatalf("ignored warning failure: %q %v", &out, err)
	}
}

type failingLogWarning struct{}

func (failingLogWarning) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWorkerLogsSelectionWithEmptyReaderInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2WorkerChild$")
	child.Env = captureV2Environment("WEFT_CAPTURE_V2_CHILD=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("capture: %v %s", err, out)
	}
	result, err := logsink.ReadTail(path, 20, logsink.ReadOptions{Source: "stdout"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Legacy || len(result.Warnings) != 0 || !bytes.Contains(result.Data, []byte("5678")) || bytes.Contains(result.Data, []byte("ABC")) || bytes.Contains(result.Data, []byte("[stderr]")) {
		t.Fatalf("generation/source contract: %+v", result)
	}
}

func TestWorkerStructuredCaptureProcessChild(t *testing.T) {
	if os.Getenv("WEFT_STRUCTURED_PROCESS") != "1" {
		return
	}
	c, err := startCapture(os.Getenv("WEFT_STRUCTURED_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	value := os.Getenv("WEFT_API_TOKEN")
	logger := slog.Default()
	logger.Info(value, slog.String("value", value), slog.Any("error", fmt.Errorf("%s", value)))
	logger.WithGroup("outer").With("bound", []byte(value)).Info("~!12345")
	logger.Info(value[:8])
	logger.Info(value[8:])
	log.Print(value)
	log.Printf("%s", value)
	log.Println(value)
	logger.Info("~!12345")
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerStructuredRawValuesBeforeTextHandler(t *testing.T) {
	for _, separator := range []string{"\n", "\"\\", "\xff", ""} {
		t.Run(fmt.Sprintf("separator-%x", separator), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker.log")
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, self, "-test.run=^TestWorkerStructuredCaptureProcessChild$")
			secret := "vwxmnopq" + separator + "rstuvwxy"
			quoted := strconv.Quote(secret)
			child.Env = append(cleanLogFixtureEnv(), "WEFT_STRUCTURED_PROCESS=1", "WEFT_STRUCTURED_PATH="+path, "WEFT_API_TOKEN="+secret)
			if out, err := child.CombinedOutput(); err != nil {
				t.Fatalf("real formatter: %v %s", err, out)
			}
			files, err := filepath.Glob(path + "*")
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte(quoted[1:len(quoted)-1])) || bytes.Contains(b, []byte("vwxmnopq")) {
					t.Fatalf("raw or escaped credential in %s", file)
				}
			}
			result, err := logsink.ReadTail(path, 100, logsink.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Legacy || !bytes.Contains(result.Data, []byte("~!12345")) || !bytes.Contains(result.Data, []byte("rstuvwxy")) {
				t.Fatalf("process control absent: %+v", result)
			}
		})
	}
}

func TestGenerationAdmissionRefreshChild(t *testing.T) {
	if os.Getenv("WEFT_GENERATION_REFRESH") != "1" {
		return
	}
	control := os.NewFile(3, "refresh-control")
	path := os.Getenv("WEFT_STRUCTURED_PATH")
	c, err := startCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = fmt.Fprintln(control, "READY_REFRESH")
	raw, err := os.ReadFile(path + logsink.GenerationSuffix) // #nosec G703 -- Parent supplies this isolated synthetic capture path; no payload-derived path is used.
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Generation string `json:"generation"`
	}
	if err = json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	// Newly generated identity strings are retained in the collector's admission
	// inventory. Refresh cannot retroactively admit those already-written bytes.
	err = c.client.Register([]string{evidence.Generation})
	var unsafe *redaction.UnsafeSecretError
	if !errors.As(err, &unsafe) || unsafe.Reason != "generated_identity" {
		_, _ = fmt.Fprintln(control, "MISSING_TYPED_ADMISSION_REFUSAL")
		t.Fatalf("generation refresh lacked typed admission refusal: %v", err)
	}
	writer, err := c.client.OpenOwned("plugin")
	if err != nil {
		t.Fatal("refusal broke unrelated capture", err)
	}
	if _, err = writer.Write([]byte("ordinary refresh refused")); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
}
func TestGenerationAdmissionRefresh(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	path := filepath.Join(t.TempDir(), "worker.log")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestGenerationAdmissionRefreshChild$")
	child.ExtraFiles = []*os.File{w}
	child.Env = append(cleanLogFixtureEnv(), "WEFT_GENERATION_REFRESH=1", "WEFT_STRUCTURED_PATH="+path)
	if out, err := child.CombinedOutput(); err != nil {
		b, _ := os.ReadFile(path)
		_ = w.Close()
		controls, _ := io.ReadAll(r)
		t.Fatalf("generation admission: %v %s captured=%s controls=%s", err, out, b, controls)
	}
	result, err := logsink.ReadTail(path, 100, logsink.ReadOptions{})
	if err != nil || !bytes.Contains(result.Data, []byte("ordinary refresh refused")) {
		t.Fatalf("capture not preserved: %+v %v", result, err)
	}
}

func TestWorkerRawGrandchildChild(t *testing.T) {
	if os.Getenv("WEFT_RAW_GRANDCHILD") != "1" {
		return
	}
	c, err := startCapture(os.Getenv("WEFT_STRUCTURED_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	child := exec.Command("/bin/sh", "-c", `/bin/sh -c 'printf "IJKLMNOP\\n1234567\\n"; printf "STUVWXYZ\\n7654321\\n" >&2' & wait`)
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	if err = child.Run(); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
}
func TestWorkerLogCaptureInheritedGrandchildFragments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestWorkerRawGrandchildChild$")
	child.Env = append(cleanLogFixtureEnv(), "WEFT_RAW_GRANDCHILD=1", "WEFT_STRUCTURED_PATH="+path, "WEFT_API_TOKEN=ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("grandchild capture: %v %s", err, out)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("IJKLMNOP")) || bytes.Contains(raw, []byte("STUVWXYZ")) || !bytes.Contains(raw, []byte("1234567")) || !bytes.Contains(raw, []byte("7654321")) {
		t.Fatalf("inherited-fd policy/control failure: %s", raw)
	}
}
