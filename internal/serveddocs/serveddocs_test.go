package serveddocs

import "testing"

// A served copy must not repeat a generated region's markers: region ids are
// repository-unique and the region belongs to its canonical source, so the copy
// keeps the rendered body and drops only the marker lines.
func TestRenderDropsGeneratedRegionMarkers(t *testing.T) {
	src := "intro\n<!-- weft:generated id=example -->\n`A`, `B`.\n<!-- /weft:generated id=example -->\ntail\n"
	want := "intro\n`A`, `B`.\ntail\n"
	if got := render(t, src); got != want {
		t.Fatalf("Render =\n%q\nwant\n%q", got, want)
	}
}

func TestRenderKeepsOtherComments(t *testing.T) {
	src := "<!-- an ordinary comment -->\ntext `<!-- weft:generated id=inline -->` in prose\n"
	if got := render(t, src); got != src {
		t.Fatalf("Render changed non-marker content:\n%q", got)
	}
}

// Markers are recognised after the same whitespace trim the docregions parser
// applies, so an indented or space-padded marker cannot survive into the copy.
func TestRenderDropsMarkersWithSurroundingWhitespace(t *testing.T) {
	src := "a\n  <!-- weft:generated id=x -->  \nbody\n\t<!-- /weft:generated id=x -->\r\nb\n"
	if got, want := render(t, src), "a\nbody\nb\n"; got != want {
		t.Fatalf("Render = %q, want %q", got, want)
	}
}

func render(t *testing.T, source string) string {
	t.Helper()
	result, err := Render([]byte(source), "docs/plugins/source.md", "internal/mcp/docs/topic.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(result)
}

func TestRenderRebasesLinkDestinations(t *testing.T) {
	const source = "[source](../guide.md#heading) and [same](#here)\n" +
		"![diagram][image] and [duplicate][image]\n" +
		"[image]: <media/a%20b.png?view=1#panel>\n" +
		"[directory](media/) and [external](https://example.org/x)\n" +
		"`[example](../example.md)`"
	const want = "[source](../../../docs/guide.md#heading) and [same](#here)\n" +
		"![diagram][image] and [duplicate][image]\n" +
		"[image]: <../../../docs/plugins/media/a%20b.png?view=1#panel>\n" +
		"[directory](../../../docs/plugins/media/) and [external](https://example.org/x)\n" +
		"`[example](../example.md)`"
	if got := render(t, source); got != want {
		t.Fatalf("rendered body:\n%s\nwant:\n%s", got, want)
	}
}
