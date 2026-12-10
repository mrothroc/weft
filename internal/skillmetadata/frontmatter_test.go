package skillmetadata

import (
	"strings"
	"testing"
)

func TestDescription(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"plain", "---\nname: a\ndescription: trigger\n---\n# Body\n", "trigger"},
		{"folded", "---\ndescription: >-\n  first\n  second\n---\n", "first second"},
		{"literal", "---\ndescription: |\n  first\n  second\n---\n", "first\nsecond\n"},
		{"quoted", "---\ndescription: 'Use: # Unicode →'\n---\n", "Use: # Unicode →"},
		{"crlf", "---\r\ndescription: trigger\r\n---\r\nbody", "trigger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Description([]byte(tc.input))
			if err != nil || got != tc.want {
				t.Fatalf("description=%q err=%v want=%q", got, err, tc.want)
			}
		})
	}
}

func TestDescriptionRefusesInvalidSources(t *testing.T) {
	for _, input := range []string{
		"# no frontmatter\n", "---\ndescription: x\n", "---\nname: a\n---\n",
		"---\ndescription: ' '\n---\n", "---\ndescription: 42\n---\n",
		"---\ndescription: [x]\n---\n", "---\ndescription: x\ndescription: y\n---\n",
		"---\ndescription: [\n---\n", "---\ndescription: " + strings.Repeat("界", 1025) + "\n---\n",
	} {
		if _, err := Description([]byte(input)); err == nil {
			t.Errorf("accepted invalid input %q", input)
		}
	}
}
