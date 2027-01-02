package verification

import (
	"strings"
	"testing"
)

func TestAcceptanceEventsRequireCompleteNamedRun(t *testing.T) {
	const start = `{"Action":"start","Package":"p"}` + "\n"
	const run = `{"Action":"run","Package":"p","Test":"TestX"}` + "\n"
	const pass = `{"Action":"pass","Package":"p","Test":"TestX"}` + "\n"
	const end = `{"Action":"pass","Package":"p"}` + "\n"
	full := start + run + pass + end
	for name, s := range map[string]string{
		"complete":     full,
		"wrongPackage": strings.ReplaceAll(full, `"p"`, `"q"`),
		"wrongTest":    strings.ReplaceAll(full, "TestX", "TestXExtra"),
		"logOnly":      start + `{"Action":"output","Package":"p","Output":"--- PASS: TestX"}` + "\n" + end,
		"missingRun":   start + pass + end,
		"incomplete":   start + run + pass,
		"trailing":     full + "{",
		"duplicate":    full + end,
		"skip":         start + run + strings.Replace(pass, "pass", "skip", 1) + end,
		"failed":       start + run + strings.Replace(pass, "pass", "fail", 1) + end,
	} {
		t.Run(name, func(t *testing.T) {
			e := acceptanceEvents{packages: map[string]*packageEvents{"p": {}}, names: map[string]bool{"TestX": false}}
			for i := range len(s) {
				if _, err := e.Write([]byte{s[i]}); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.outcome([]string{"TestX"}); (err == nil) != (name == "complete") {
				t.Fatalf("unexpected outcome %v", err)
			}
		})
	}
}
