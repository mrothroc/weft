package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocsGetPositionalAndFlag(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(dir, "cache"))
	if err := os.MkdirAll(filepath.Join(dir, ".weft", "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	const body = "# Positional probe\nAn isolated documentation body.\n"
	if err := os.WriteFile(filepath.Join(dir, ".weft", "docs", "probe.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var outputs []string
	for _, argv := range [][]string{{"docs", "get", "--topic", "probe"}, {"docs", "get", "probe"}} {
		_ = docsGetCmd.Flags().Set("topic", "")
		docsGetCmd.Flags().Lookup("topic").Changed = false
		rootCmd.SetArgs(argv)
		var err error
		out := captureStdout(t, func() { err = executeFixtureRoot(t) })
		if err != nil || out != body {
			t.Errorf("weft %s did not resolve topic: err=%v output=%q", strings.Join(argv, " "), err, out)
		}
		t.Logf("weft %s: err=%v body=%q", strings.Join(argv, " "), err, out)
		outputs = append(outputs, out)
	}
	if outputs[0] != outputs[1] {
		t.Error("positional and flag bodies differ")
	}
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		_ = docsGetCmd.Flags().Set("topic", "")
		docsGetCmd.Flags().Lookup("topic").Changed = false
	})
}
