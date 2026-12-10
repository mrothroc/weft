package cli

import (
	"bytes"
	"embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/mcp/docs"
)

func TestDocsCLIProvenance(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	const topic = "cli-provenance-proof"
	const body = "Exact body without final newline"
	docs.RegisterPluginTopicWithSource("proof-owner", topic, "proof description", body, "", nil, docs.SourceInfo{Tier: "user", Rank: 3})
	run := func(t *testing.T, cmd *cobra.Command, args []string, output string, provenance bool) string {
		t.Helper()
		if err := cmd.Flags().Set("output", output); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Flags().Set("output", "text") })
		if cmd == docsGetCmd {
			if err := cmd.Flags().Set("provenance", map[bool]string{true: "true", false: "false"}[provenance]); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Flags().Set("provenance", "false") })
		}
		var out bytes.Buffer
		cmd.SetOut(&out)
		t.Cleanup(func() { cmd.SetOut(nil) })
		var err error
		stdout := captureStdout(t, func() { err = cmd.RunE(cmd, args) })
		if err != nil {
			t.Fatal(err)
		}
		if out.Len() == 0 {
			t.Fatal("cmd.SetOut received no output")
		}
		if stdout != "" {
			t.Fatal("output also went directly to stdout")
		}
		return out.String()
	}
	t.Run("text", func(t *testing.T) {
		out := run(t, docsGetCmd, []string{topic}, "text", true)
		if strings.Contains(out, body) || !strings.Contains(out, "proof-owner") || !strings.Contains(out, "source_sha256") {
			t.Fatalf("provenance-only text: %s", out)
		}
	})
	t.Run("json", func(t *testing.T) {
		out := run(t, docsGetCmd, []string{topic}, "json", true)
		var got docs.ResolvedTopic
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got.Content != body || got.Provenance.Owner != "proof-owner" || got.Provenance.SourceSHA256 != docs.Digest(body) || got.Provenance.RenderedSHA256 != docs.Digest(body) {
			t.Fatalf("combined result: %+v", got)
		}
	})
	t.Run("unflagged", func(t *testing.T) {
		if out := run(t, docsGetCmd, []string{topic}, "text", false); out != body {
			t.Fatalf("body changed: %q", out)
		}
	})
	t.Run("unflagged_json", func(t *testing.T) {
		out := run(t, docsGetCmd, []string{topic}, "json", false)
		var got struct{ Topic, Content string }
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got.Topic != topic || got.Content != body {
			t.Fatalf("topic result: %+v", got)
		}
	})
	t.Run("list_text", func(t *testing.T) {
		out := run(t, docsListCmd, nil, "text", false)
		if !strings.Contains(out, "OWNER") || !strings.Contains(out, "SOURCE") {
			t.Fatalf("missing columns: %s", out)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, topic+" ") && (!strings.Contains(line, "proof-owner") || !strings.Contains(line, "user")) {
				t.Fatalf("wrong provider: %s", line)
			}
		}
	})
	t.Run("list_json", func(t *testing.T) {
		out := run(t, docsListCmd, nil, "json", false)
		var rows []struct{ Name, Owner, Source string }
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == topic {
				if r.Owner != "proof-owner" || r.Source != "user" {
					t.Fatalf("wrong provider: %+v", r)
				}
				return
			}
		}
		t.Fatal("missing topic")
	})
}

func TestDocsListUnavailableRow(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	const broken = "list-unavailable-proof"
	const good = "list-good-proof"
	docs.RegisterPluginTopicsFor("broken", []docs.Topic{{Name: broken}}, embed.FS{}, []string{"missing.md"})
	// Repair the process-global fixture after this test.
	t.Cleanup(func() {
		docs.RegisterPluginTopicWithSource("repair", broken, "", "repaired", "", nil, docs.SourceInfo{Tier: "project", Rank: 4})
	})
	docs.RegisterPluginTopicWithContent("good-owner", good, "", "body")
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			if err := docsListCmd.Flags().Set("output", format); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = docsListCmd.Flags().Set("output", "text") })
			var err error
			out := captureStdout(t, func() { err = docsListCmd.RunE(docsListCmd, nil) })
			if err != nil {
				t.Fatalf("inventory aborted: %v", err)
			}
			rows := map[string][2]string{}
			if format == "json" {
				var decoded []struct{ Name, Owner, Source string }
				if err := json.Unmarshal([]byte(out), &decoded); err != nil {
					t.Fatal(err)
				}
				for _, r := range decoded {
					rows[r.Name] = [2]string{r.Owner, r.Source}
				}
			} else {
				for _, line := range strings.Split(out, "\n") {
					fields := strings.Fields(line)
					if len(fields) >= 3 {
						rows[fields[0]] = [2]string{fields[1], fields[2]}
					}
				}
			}
			if rows[broken] != [2]string{"unavailable", "unavailable"} {
				t.Fatalf("broken row: %v", rows[broken])
			}
			if rows[good][0] != "good-owner" {
				t.Fatalf("good row: %v", rows[good])
			}
			if _, ok := rows["platform-overview"]; !ok {
				t.Fatal("core topic missing")
			}
		})
	}
}
