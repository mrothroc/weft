package weftsdlc

import (
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

// The shipped examples use either MCP command notation or a served-doc
// invocation template. Check the arguments of each call independently.
func TestShippedPlanReviewExamplesHaveRoot(t *testing.T) {
	repo := os.DirFS("../..")
	for _, pattern := range []string{
		"plugins/*/skills",
		"plugins/*/skill.md",
		"plugins/*/docs",
		"sdlc-contract/docs",
		"internal/mcp/docs",
	} {
		roots, err := fs.Glob(repo, pattern)
		if err != nil || len(roots) == 0 {
			t.Fatalf("find shipped content at %s: %v (matches: %d)", pattern, err, len(roots))
		}
		for _, root := range roots {
			err := fs.WalkDir(repo, root, func(file string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() || path.Ext(file) != ".md" {
					return nil
				}
				body, err := fs.ReadFile(repo, file)
				if err != nil {
					return err
				}
				checkPlanReviewRoots(t, file, string(body))
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

var (
	planReviewCommand  = regexp.MustCompile(`\breleases\s+action=review\b((?:\\\r?\n|\\[^\r\n]|[^\\\r\n\x60;])*)`)
	planReviewTemplate = regexp.MustCompile(`(?s)\{\{-?\s*invoke\s+"releases"\s+"review"\s*(.*?)\}\}`)
	commandRoot        = regexp.MustCompile(`(?:^|\s)root="<absolute-checkout-path>"(?:\s|$)`)
	templateRoot       = regexp.MustCompile(`(?:^|\s)"root"\s+"\\"<absolute-checkout-path>\\""(?:\s|-?$)`)
	releaseIDArg       = regexp.MustCompile(`(?:^|\s)release_id=`)
)

func checkPlanReviewRoots(t *testing.T, file, body string) {
	t.Helper()
	for _, matcher := range []struct {
		call *regexp.Regexp
		root *regexp.Regexp
	}{
		{planReviewCommand, commandRoot},
		{planReviewTemplate, templateRoot},
	} {
		for _, match := range matcher.call.FindAllStringSubmatchIndex(body, -1) {
			args := body[match[2]:match[3]]
			line := 1 + strings.Count(body[:match[0]], "\n")
			if !matcher.root.MatchString(args) {
				t.Errorf("%s:%d: releases review example needs root=%q", file, line, "<absolute-checkout-path>")
			}
			if releaseIDArg.MatchString(args) {
				t.Errorf("%s:%d: releases review example uses release_id=; use id= instead", file, line)
			}
		}
	}
}
