// Command lint-mirror-doc-links checks relative links in the embedded and
// staged Markdown mirrors from the location where each copy is served.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/internal/markdownlinks"
)

// Scope exclusions: HTML href/src attributes (the guard checks Markdown link
// syntax), scheme and site-root URLs (no file-relative base), and fragments
// in non-Markdown targets (their viewer owns the fragment namespace).
var mirrorRoots = []string{
	"internal/mcp/docs",
	"internal/plugin/bundled/staged/weft-local/docs",
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: lint-mirror-doc-links (run from the repository root)")
		os.Exit(2)
	}
	os.Exit(run(".", os.Stderr))
}

func run(root string, output io.Writer) int {
	status := 0
	documents := make(map[string]markdownlinks.Document)
	for _, prefix := range mirrorRoots {
		location := filepath.Join(root, filepath.FromSlash(prefix))
		err := filepath.WalkDir(location, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == location && !entry.IsDir() {
				return fmt.Errorf("%s is not a directory", path)
			}
			if entry.IsDir() || filepath.Ext(path) != ".md" {
				return nil
			}
			doc, err := readDocument(path, documents)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for _, link := range doc.Links {
				reason, err := checkLink(root, path, link.Target, documents)
				if err != nil {
					return fmt.Errorf("%s:%d: %s: %w", relative, link.Line, link.Target, err)
				}
				if reason != "" {
					// A finding that cannot be reported is an evaluation failure.
					if _, err := fmt.Fprintf(output, "%s:%d: %s (%s)\n", filepath.ToSlash(relative), link.Line, link.Target, reason); err != nil {
						return fmt.Errorf("report finding: %w", err)
					}
					status = 1
				}
			}
			return nil
		})
		if err != nil {
			// The exit status carries the result even if this line cannot be written.
			_, _ = fmt.Fprintf(output, "lint-mirror-doc-links: could not evaluate %s: %v\n", prefix, err)
			return 2
		}
	}
	if status == 0 {
		if _, err := fmt.Fprintln(output, "lint-mirror-doc-links: OK (embedded and staged mirrors)"); err != nil {
			return 2
		}
	}
	return status
}

func checkLink(root, document, target string, documents map[string]markdownlinks.Document) (string, error) {
	// Scheme URLs and root-relative URLs have no file-relative base in a
	// served Markdown body. Checking them would require a site or network.
	if strings.HasPrefix(target, "/") {
		return "", nil
	}
	destination, err := url.Parse(target)
	if err != nil {
		return "invalid link destination", nil
	}
	if destination.Scheme != "" {
		return "", nil
	}

	path := document
	if destination.Path != "" {
		path = filepath.Join(filepath.Dir(document), filepath.FromSlash(destination.Path))
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return "", err
		}
		if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "destination leaves the source tree", nil
		}
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "destination does not exist", nil
	}
	if err != nil {
		return "", err
	}
	// Markdown anchors have a document-defined namespace. Fragments on
	// other file types are interpreted by that file type's viewer.
	if destination.Fragment != "" && !info.IsDir() && filepath.Ext(path) == ".md" {
		doc, err := readDocument(path, documents)
		if err != nil {
			return "", err
		}
		if !doc.Anchors[destination.Fragment] {
			return "anchor does not exist", nil
		}
	}
	return "", nil
}

func readDocument(path string, cache map[string]markdownlinks.Document) (markdownlinks.Document, error) {
	if doc, ok := cache[path]; ok {
		return doc, nil
	}
	source, err := os.ReadFile(path) // #nosec G304 -- repository Markdown selected by the link guard
	if err != nil {
		return markdownlinks.Document{}, err
	}
	if !utf8.Valid(source) {
		return markdownlinks.Document{}, fmt.Errorf("%s is not valid UTF-8", path)
	}
	doc := markdownlinks.Scan(source)
	cache[path] = doc
	return doc, nil
}
