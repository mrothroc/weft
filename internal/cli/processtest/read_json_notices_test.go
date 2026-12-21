//go:build darwin || linux

package processtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

const readNoticeProvider = "read-json-notice-fixture"

func TestReadJSONNotices(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newReadJSONProject(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := ".weft/plugins/" + readNoticeProvider + "/"
	f.write(t, dir+"plugin.yaml", `name: read-json-notice-fixture
version: 1.0.0
transport: stdio
binary: ./provider
components:
  tools:
    enabled: true
bundle:
  tools:
    - name: notice-probe
      schema_path: schema.json
`, 0600)
	f.write(t, dir+"schema.json", `{"type":"object","properties":{"action":{"type":"string","enum":["list"]},"scenario":{"type":"string"}}}`, 0600)
	shellQuote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	f.write(t, dir+"provider", "#!/bin/sh\nexec "+shellQuote(self)+" -test.run='^TestReadNoticeProviderChild$' -- serve-notice-fixture\n", 0700)

	for _, tc := range []struct {
		name string
		exit int
		more bool
	}{
		{"routed failure", 7, true},
		{"success", 0, true},
		{"terminal page", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, exit := f.run(t, "notice-probe", "list", "--scenario", tc.name, "--output-format", "json")
			if exit != tc.exit || !json.Valid(out) {
				t.Fatalf("expected one JSON value and exit %d, got exit=%d stdout=%q stderr=%q", tc.exit, exit, out, stderr)
			}
			var result struct {
				Items      []struct{ Name string }
				Pagination struct {
					Offset, Count int
					HasMore       bool `json:"has_more"`
				}
				Meta struct {
					Serving struct{ ID, Origin string } `json:"serving_plugin"`
				} `json:"_meta"`
			}
			if err := json.Unmarshal(out, &result); err != nil || len(result.Items) != 1 ||
				result.Items[0].Name != "notice-row" || result.Pagination.Offset != 4 ||
				result.Pagination.Count != 1 || result.Pagination.HasMore != tc.more ||
				result.Meta.Serving.ID != readNoticeProvider || result.Meta.Serving.Origin != "project" {
				t.Fatalf("unexpected provider page %s (%v)", out, err)
			}
			if diagnostic := string(stderr); strings.Contains(diagnostic, "rerun with --offset 5") != tc.more ||
				strings.Contains(diagnostic, "plugin build-version check:") != (tc.exit != 0) ||
				(tc.exit != 0 && !strings.Contains(diagnostic, "weft plugin check "+readNoticeProvider)) {
				t.Fatalf("unexpected stderr %q", stderr)
			}
		})
	}
}

func TestReadNoticeProviderChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "serve-notice-fixture" {
		return
	}
	if err := serveToolFixture(readNoticeProvider, replyReadNoticeFixture); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func serveToolFixture(name string, reply func(*transport.Writer, transport.Request) error) error {
	return serveComponentFixture(name, []string{"tools"}, reply)
}

func serveComponentFixture(name string, components []string, reply func(*transport.Writer, transport.Request) error) error {
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	for {
		frame, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var req transport.Request
		if err := json.Unmarshal(frame, &req); err != nil {
			return err
		}
		switch req.Type {
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{
				Type: transport.TypeInitResponse, Name: name, Version: "1.0.0",
				Components: components, ProtocolVersion: transport.ProtocolVersion,
			})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			err = reply(writer, req)
		default:
			return fmt.Errorf("unexpected fixture frame %q", req.Type)
		}
		if err != nil {
			return err
		}
	}
}

func replyReadNoticeFixture(writer *transport.Writer, req transport.Request) error {
	var input struct {
		Arguments struct{ Scenario string }
	}
	if err := json.Unmarshal(req.Params, &input); err != nil {
		return err
	}
	exit := 0
	if input.Arguments.Scenario == "routed failure" {
		exit = 7
	}
	more := input.Arguments.Scenario != "terminal page"
	page := `{"items":[{"name":"notice-row"}],"pagination":{"offset":4,"count":1,"has_more":` + strconv.FormatBool(more) + "}}\n"
	result, err := json.Marshal(coreplugin.CLIControlEnvelope{CLI: &coreplugin.CLIControl{Stdout: page, ExitCode: exit}})
	if err != nil {
		return err
	}
	return writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: result})
}
