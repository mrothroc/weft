// Command gen-skill-descriptions derives shipped skill metadata from source frontmatter.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"wefthq.dev/weft/internal/skillmetadata"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, out io.Writer) int {
	flags := flag.NewFlagSet("gen-skill-descriptions", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", ".", "repository root")
	write := flags.Bool("write", false, "generate canonical manifest descriptions")
	check := flags.Bool("check", false, "check canonical and staged descriptions without writing")
	exclude := flags.String("exclude-manifest", "", "relative manifest owned by another generator")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *write == *check || flags.NArg() != 0 || (*check && *exclude != "") {
		_, _ = fmt.Fprintln(out, "choose exactly one of --write and --check; exclusions are write-only")
		return 2
	}
	var err error
	if *check {
		var findings []string
		findings, err = skillmetadata.CheckRoot(*root)
		if err == nil && len(findings) != 0 {
			for _, finding := range findings {
				_, _ = fmt.Fprintln(out, "skill description mismatch:", finding)
			}
			return 1
		}
	} else {
		_, err = skillmetadata.GenerateRoot(*root, *exclude)
	}
	if err != nil {
		_, _ = fmt.Fprintln(out, "skill descriptions:", err)
		if skillmetadata.IsPolicy(err) {
			return 1
		}
		return 2
	}
	_, _ = fmt.Fprintln(out, "skill descriptions: OK")
	return 0
}
