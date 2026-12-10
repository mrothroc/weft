//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

const captureIncidentLine = "transition in_progress -> implementing failed at time 02:46Z: 401 API key expired"
const captureIncidentKey = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZq2m4n6r8"

func TestWorkerCaptureCompleteFields(t *testing.T) {
	const dKey = "d7b2c490d169a57f"
	const kKey = "k4c8609f2a73b15d"
	const eKey = "e8c630fba2579d41"
	// The rendered event sends its numeric visit through the scalar sanitizer.
	const numericKey = "3987654321098765"
	var inventory redaction.Inventory
	if err := inventory.Admit(dKey, kKey, eKey, numericKey); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, output string, fields ...string) {
		t.Helper()
		for _, key := range []string{dKey, kKey, eKey, numericKey} {
			if strings.Contains(output, key) {
				t.Fatal("whole credential leaked")
			}
		}
		if !strings.Contains(output, redaction.Marker) {
			t.Fatal("missing redaction marker")
		}
		for _, field := range fields {
			if !strings.Contains(output, field) {
				t.Errorf("lost %q in %q", field, output)
			}
		}
	}
	t.Run("slog", func(t *testing.T) {
		var out bytes.Buffer
		logger := slog.New(newStructuredCaptureHandlerInventory(&out, inventory.Matcher))
		logger.Info("executor registered", "task_id", "fixture", "action", "executing task",
			"detail", "401 API key expired", "result", "state completed", "status", "complete",
			"credentials", strings.Join([]string{dKey, kKey, eKey}, " "))
		check(t, out.String(), `msg="executor registered"`, "task_id=fixture", `action="executing task"`,
			`detail="401 API key expired"`, `result="state completed"`, "status=complete ",
			`credentials="[REDACTED] [REDACTED] [REDACTED]"`)
	})
	t.Run("payload", func(t *testing.T) {
		item := dispatchDisplayEvent{event: executor.RunEvent{Payload: []byte(`{"messages":["401 API key expired","executing task","complete"],"credential":"` + eKey + `"}`)}}
		safe, err := sanitizeWorkerDisplayEvent(item, inventory.Matcher(), &redaction.PatternPolicy{})
		if err != nil {
			t.Fatal(err)
		}
		check(t, string(safe.event.Payload), `"401 API key expired"`, `"executing task"`, `"complete"`,
			`"credential":"[REDACTED]"`)
	})
	t.Run("render", func(t *testing.T) {
		item := dispatchDisplayEvent{event: executor.RunEvent{Kind: "state_ack",
			Payload: []byte(`{"state":"state completed","from":"` + numericKey + `","visit":43}`)}}
		out, err := renderWorkerDisplayEvent(item, inventory.Matcher(), &redaction.PatternPolicy{})
		if err != nil {
			t.Fatal(err)
		}
		check(t, out, `state="state completed"`, `from="[REDACTED]"`, "visit=43 ")
	})
}

func TestWorkerStructuredIncidentLineReadable(t *testing.T) {
	var out bytes.Buffer
	var inventory redaction.Inventory
	if err := inventory.Admit(captureIncidentKey); err != nil {
		t.Fatal(err)
	}
	handler := newStructuredCaptureHandlerInventory(&out, inventory.Matcher)
	logger := slog.New(handler).WithGroup("task_details").With("value", captureIncidentLine)
	logger.Info(captureIncidentLine, "detail", captureIncidentLine, "credential", captureIncidentKey)
	if strings.Count(out.String(), captureIncidentLine) != 3 {
		t.Fatalf("incident line lost in structured output: %q", out.String())
	}
	assertCaptureIncidentMask(t, out.String())
}

func TestWorkerEventIncidentLineReadable(t *testing.T) {
	const numericKey = "9876543298765432"
	matcher := redaction.New(captureIncidentKey, numericKey)
	var policy redaction.PatternPolicy
	payload, err := json.Marshal(executor.GateEvaluationRecord{FromState: "in_progress", ToState: "implementing", Diagnostic: captureIncidentLine, GateReason: captureIncidentKey, Attempt: 401})
	if err != nil {
		t.Fatal(err)
	}
	item := dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", RunID: "run-fixture", Payload: payload}, confirmed: true}
	got, err := renderWorkerDisplayEvent(item, matcher, &policy)
	if err != nil {
		t.Fatal(err)
	}
	assertCaptureIncidentMask(t, got)
	for _, keep := range []string{captureIncidentLine, "edge=\"in_progress->implementing\"", "evaluation_attempt=401", "run=\"run-fixture\"", "audit=confirmed"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("incident event lost %q in %q", keep, got)
		}
	}
	if !bytes.Equal(item.event.Payload, payload) {
		t.Fatal("physical event was modified")
	}
	item.event.Kind = "state_ack"
	item.event.Payload = []byte(`{"state":"implementing","visit":` + numericKey + `}`)
	got, err = renderWorkerDisplayEvent(item, matcher, &policy)
	if err != nil || !strings.Contains(got, "visit="+redaction.Marker) || strings.Contains(got, numericKey) {
		t.Fatalf("numeric credential was not masked: %q, %v", got, err)
	}
}

func assertCaptureIncidentMask(t *testing.T, output string) {
	t.Helper()
	if strings.Contains(output, captureIncidentKey) || !strings.Contains(output, redaction.Marker) {
		t.Fatal("missing whole credential mask")
	}
}

func TestCaptureIncidentCollectorChild(t *testing.T) {
	path := os.Getenv("WEFT_TEST_INCIDENT_COLLECTOR")
	if path == "" {
		return
	}
	collectorBeforeRead = func(int) int { return redaction.MinEnvValueLen - 1 }
	if err := runWorkerLogCollector(path, logsink.Options{MaxSizeBytes: 2048, MaxBackups: 4}); err != nil {
		t.Fatal(err)
	}
}

type incidentCollector struct {
	input      map[int]*os.File
	ack        *os.File
	cmd        *exec.Cmd
	path       string
	diagnostic bytes.Buffer
}

func startIncidentCollector(t *testing.T, key string) *incidentCollector {
	t.Helper()
	c := &incidentCollector{input: map[int]*os.File{}, path: filepath.Join(t.TempDir(), "worker.log")}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c.cmd = exec.CommandContext(ctx, self, "-test.run=^TestCaptureIncidentCollectorChild$")
	c.cmd.Env = captureV2Environment("WEFT_TEST_INCIDENT_COLLECTOR="+c.path, "WEFT_API_TOKEN="+key)
	c.cmd.Stderr = &c.diagnostic
	var ready *os.File
	for fd := 3; fd <= 11; fd++ {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		if fd == 5 || fd == 10 {
			c.cmd.ExtraFiles = append(c.cmd.ExtraFiles, w)
			if fd == 5 {
				ready = r
			} else {
				c.ack = r
			}
		} else {
			c.cmd.ExtraFiles = append(c.cmd.ExtraFiles, r)
			c.input[fd] = w
		}
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c.cmd.ProcessState == nil {
			_ = c.cmd.Process.Kill()
			_ = c.cmd.Wait()
		}
	})
	for _, f := range c.cmd.ExtraFiles {
		_ = f.Close()
	}
	_ = ready.SetReadDeadline(time.Now().Add(10 * time.Second))
	status, err := io.ReadAll(ready)
	if err != nil || string(status) != "READY 2\n" {
		t.Fatalf("collector readiness %q: %v", status, err)
	}
	return c
}

func (c *incidentCollector) client(t *testing.T) *logsink.CaptureClient {
	t.Helper()
	client := logsink.NewCaptureClient(c.input[8], c.ack)
	t.Cleanup(func() { _ = client.Disconnect() })
	return client
}

func (c *incidentCollector) finish(t *testing.T, crash bool) string {
	t.Helper()
	for _, f := range c.input {
		_ = f.Close()
	}
	if err := c.cmd.Wait(); err != nil {
		t.Fatalf("collector failed: %v: %s", err, &c.diagnostic)
	}
	if crash {
		b, err := os.ReadFile(logsink.CrashPath(c.path))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var out strings.Builder
	for _, suffix := range []string{".4", ".3", ".2", ".1", ""} {
		data, err := os.ReadFile(c.path + suffix)
		if err == nil {
			out.Write(data)
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return out.String()
}

func writeIncident(t *testing.T, w io.Writer, text string) {
	t.Helper()
	if _, err := io.WriteString(w, text); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerCollectorIncidentLineReadable(t *testing.T) {
	for _, route := range []struct {
		name   string
		fd     int
		source string
	}{
		{"raw_stdout", 3, "stdout"}, {"raw_stderr", 6, "stderr"}, {"crash_pipe", 9, "crash"},
		{"headless_command_out", 0, "diagnostic"}, {"headless_command_err", 0, "diagnostic"},
		{"cli_engine_stdout", 0, "engine.stdout"}, {"cli_engine_stderr", 0, "engine.stderr"},
	} {
		t.Run(route.name, func(t *testing.T) {
			c := startIncidentCollector(t, captureIncidentKey)
			var w io.Writer
			closeWriter := func() error { return nil }
			switch {
			case route.fd != 0:
				w = c.input[route.fd]
			case route.source == "diagnostic":
				cmd := &cobra.Command{}
				if err := routeHeadlessCommandOutput(cmd, c.client(t)); err != nil {
					t.Fatal(err)
				}
				w = cmd.OutOrStdout()
				if route.name == "headless_command_err" {
					w = cmd.ErrOrStderr()
				}
			default:
				uninstall := logsink.InstallCapture(c.client(t))
				defer uninstall()
				var err error
				dst := os.Stdout
				if route.source == "engine.stderr" {
					dst = os.Stderr
				}
				w, closeWriter, err = logsink.ResolveCaptureOutput(dst, route.source)
				if err != nil {
					t.Fatal(err)
				}
			}
			middle := captureIncidentKey[19 : 19+redaction.MinEnvValueLen]
			writeIncident(t, w, captureIncidentLine+"\n")
			writeIncident(t, w, captureIncidentKey[:13])
			writeIncident(t, w, captureIncidentKey[13:]+"\n")
			writeIncident(t, w, "!!"+middle+"!!\n")
			if err := closeWriter(); err != nil {
				t.Fatal(err)
			}
			got := c.finish(t, route.fd == 9)
			assertCaptureIncidentMask(t, got)
			if strings.Contains(got, middle) {
				t.Fatal("qualifying fragment persisted")
			}
			if !strings.Contains(got, captureIncidentLine) {
				t.Fatalf("incident line lost on %s", route.name)
			}
		})
	}
}

func TestWorkerCollectorMasksSameDescriptorFragment(t *testing.T) {
	t.Run("raw_stdout", func(t *testing.T) {
		c := startIncidentCollector(t, captureIncidentKey)
		// The second writer separates an initial short piece from a middle
		// window. The collector fixture limits reads so that the window spans reads.
		middle := captureIncidentKey[19 : 19+redaction.MinEnvValueLen]
		writeIncident(t, c.input[3], "!!"+captureIncidentKey[:3])
		injected := make(chan error, 1)
		go func() { _, err := io.WriteString(c.input[3], "!foreign!"); injected <- err }()
		if err := <-injected; err != nil {
			t.Fatal(err)
		}
		writeIncident(t, c.input[3], middle+"!!\n")
		for range 4 {
			writeIncident(t, c.input[3], strings.Repeat("!", 600)+"\n")
		}
		got := c.finish(t, false)
		if strings.Contains(got, middle) {
			t.Fatal("qualifying fragment reached disk")
		}
		if !strings.Contains(got, "!foreign!") || !strings.Contains(got, redaction.Marker) {
			t.Fatal("missing persisted witness")
		}
		if _, err := os.Stat(c.path + ".1"); err != nil {
			t.Fatal("rotation witness missing", err)
		}
	})
}

func TestCollectorPendingAdmissionIncidentLineReadable(t *testing.T) {
	c := startIncidentCollector(t, "")
	client := c.client(t)
	w, err := client.Open("diagnostic")
	if err != nil {
		t.Fatal(err)
	}
	middle := captureIncidentKey[19 : 19+redaction.MinEnvValueLen]
	// The first DATA record completes when the second supplies a newline,
	// but the second record is held by pattern policy for its trailing text.
	// This leaves the first record in assembly without a newline at ADD_SECRET.
	writeIncident(t, w, captureIncidentLine+" !"+middle+"!")
	writeIncident(t, w, "\n!next")
	if err := client.Register([]string{captureIncidentKey}); err != nil {
		t.Fatal(err)
	}
	writeIncident(t, w, "\n"+captureIncidentKey+"\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := c.finish(t, false)
	assertCaptureIncidentMask(t, got)
	if strings.Contains(got, middle) {
		t.Fatal("unpublished fragment escaped admission rescan")
	}
	if !strings.Contains(got, captureIncidentLine) {
		t.Fatal("incident line lost in pending admission rescan")
	}
}

func TestCollectorManagedUnclassifiedStreamUsesSharedFragments(t *testing.T) {
	c := startIncidentCollector(t, captureIncidentKey)
	client := c.client(t)
	middle := captureIncidentKey[19 : 19+redaction.MinEnvValueLen]
	for _, route := range []struct {
		open  func(string) (*logsink.CaptureWriter, error)
		label string
	}{
		{client.Open, "unknown-owner"},
		{client.OpenOwned, "owned"},
	} {
		w, err := route.open("diagnostic")
		if err != nil {
			t.Fatal(err)
		}
		writeIncident(t, w, route.label+" !"+middle+"!\n")
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	got := c.finish(t, false)
	if !strings.Contains(got, "unknown-owner !"+redaction.Marker+"!") || !strings.Contains(got, "owned !"+middle+"!") {
		t.Fatalf("collector did not classify OPEN before persisting: %q", got)
	}
}
