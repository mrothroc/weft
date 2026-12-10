package cliartifact

import "errors"

var errUncacheableIdentity = errors.New("uncacheable native file identity")

func proofStampFailure(err error) (string, error) {
	if errors.Is(err, errUncacheableIdentity) {
		return "", nil
	}
	return "", err
}
func proofStampMatches(want, got string, err error) bool {
	return want != "" && err == nil && want == got
}
