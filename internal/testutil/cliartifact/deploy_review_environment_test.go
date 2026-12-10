package cliartifact

import (
	"reflect"
	"testing"
)

func TestEnvironmentNamePlatformRules(t *testing.T) {
	for _, tc := range []struct {
		goos, want string
		replaced   []string
	}{
		{"windows", "last", []string{"OTHER=kept", "PATH=new"}},
		{"linux", "first", []string{"Path=last", "OTHER=kept", "PATH=new"}},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			env := []string{"PATH=older", "PATH=first", "Path=last", "OTHER=kept"}
			if got := environmentValueForOS(env, "PATH", tc.goos); got != tc.want {
				t.Errorf("value = %q, want %q", got, tc.want)
			}
			if got := replaceEnvForOS(env, "PATH", "new", tc.goos); !reflect.DeepEqual(got, tc.replaced) {
				t.Errorf("replacement = %q, want %q", got, tc.replaced)
			}
		})
	}
}
