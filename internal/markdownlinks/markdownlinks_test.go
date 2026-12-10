package markdownlinks

import (
	"reflect"
	"testing"
)

func TestScanDestinationsAndAnchors(t *testing.T) {
	source := "# A heading\n\n" +
		"A setext heading\n----------------\n\n" +
		"> [ref]: <file name.md#fragment> \"reference title\"\n" +
		"> [title with `[code]`][ref]\n\n" +
		"[![icon](icon.png)](guide(test).md \"no [ref] in titles\")\n" +
		"`<a id='code-anchor'></a>` <a id='real-anchor'></a>\n" +
		"<!-- [comment](ignored.md) -->\n" +
		"\n    [indented](ignored.md)\n"
	doc := Scan([]byte(source))

	var targets, spans []string
	for _, link := range doc.Links {
		targets = append(targets, link.Target)
		spans = append(spans, source[link.Start:link.End])
	}
	want := []string{"file name.md#fragment", "guide(test).md", "icon.png"}
	if !reflect.DeepEqual(targets, want) || !reflect.DeepEqual(spans, want) {
		t.Fatalf("targets = %q, spans = %q, want %q", targets, spans, want)
	}
	for _, anchor := range []string{"a-heading", "a-setext-heading", "real-anchor"} {
		if !doc.Anchors[anchor] {
			t.Errorf("missing anchor %q", anchor)
		}
	}
	if doc.Anchors["code-anchor"] {
		t.Fatal("inline code supplied an anchor")
	}
}
