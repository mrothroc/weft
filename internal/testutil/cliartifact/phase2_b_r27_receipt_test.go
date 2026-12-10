package cliartifact

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

type r27ReceiptDifference struct {
	Fields          []string
	EnvironmentKeys []string
}

// A diagnostic only: never changes a receipt or the production refusal. The
// reconstructed shim environment must hash to the actual owner-written receipt
// before its key names can explain a difference. No environment values escape.
func r27DescribeReceipt(c BuildContext, r compileReceipt, cwd string, expected, executed, args []string, executableSHA string) (r27ReceiptDifference, error) {
	d := r27ReceiptDifference{Fields: []string{}, EnvironmentKeys: []string{}}
	if environmentDigest(executed) != r.EnvironmentSHA {
		return d, fmt.Errorf("r27_refused: unexplained executed environment")
	}
	for _, field := range []struct {
		name      string
		different bool
	}{
		{"ProgramSHA", r.ProgramSHA != c.GoSHA}, {"Directory", r.Directory != cwd},
		{"EnvironmentSHA", r.EnvironmentSHA != environmentDigest(expected)},
		{"Args", !reflect.DeepEqual(r.Args, args)}, {"ExecutableSHA", r.ExecutableSHA != executableSHA},
	} {
		if field.different {
			d.Fields = append(d.Fields, field.name)
		}
	}
	values := func(env []string) map[string]string {
		m := map[string]string{}
		for _, entry := range compilerEnvironmentKey(env) {
			key, value, _ := strings.Cut(entry, "=")
			m[key] = value
		}
		return m
	}
	a, b := values(expected), values(executed)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for k := range keys {
		av, ap := a[k]
		bv, bp := b[k]
		if av != bv || ap != bp {
			d.EnvironmentKeys = append(d.EnvironmentKeys, k)
		}
	}
	sort.Strings(d.EnvironmentKeys)
	return d, nil
}
