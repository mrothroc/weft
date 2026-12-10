package cliartifact

import (
	"errors"
	"os"
	"sync"
)

type enrollmentFixture struct {
	sync.Mutex
	path string
}

// AcquireEnrollmentFixture publishes the verified output of one fixed recipe
// for the artifact run. The callback owns recipe synthesis and attestation.
func AcquireEnrollmentFixture(kind DriverDelta, build func(dir string) (string, error)) (string, error) {
	switch kind {
	case EnrollmentOverlay:
		return artifacts.enrollmentOverlay.acquire(kind, build)
	case EnrollmentWAL:
		return artifacts.enrollmentWAL.acquire(kind, build)
	default:
		return "", unsupported("unknown enrollment fixture recipe")
	}
}

func (fixture *enrollmentFixture) acquire(kind DriverDelta, build func(dir string) (string, error)) (path string, err error) {
	fixture.Lock()
	defer fixture.Unlock()
	if fixture.path != "" {
		return fixture.path, nil
	}
	dir, err := FixtureWorkspace(string(kind) + "-")
	if err != nil {
		return "", err
	}
	defer func() {
		if fixture.path == "" {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	path, err = build(dir)
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", unsupported("enrollment fixture did not publish a driver")
	}
	fixture.path = path
	return path, nil
}
