package daemonproto

import (
	"reflect"
	"testing"
)

func TestMissingDistinctActorExtensions(t *testing.T) {
	required := ArtifactDistinctActorExtensions()
	if missing := MissingDistinctActorExtensions(ArtifactHookContract{Extensions: required}); len(missing) != 0 {
		t.Fatalf("complete contract reported missing %v", missing)
	}
	for _, dropped := range required {
		extensions := make([]string, 0, len(required)-1)
		for _, ext := range required {
			if ext != dropped {
				extensions = append(extensions, ext)
			}
		}
		missing := MissingDistinctActorExtensions(ArtifactHookContract{Extensions: extensions})
		if !reflect.DeepEqual(missing, []string{dropped}) {
			t.Fatalf("dropping %s reported %v", dropped, missing)
		}
	}
}
