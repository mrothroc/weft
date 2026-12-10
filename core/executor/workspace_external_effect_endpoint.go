package executor

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	effectHTTPSAuth                 = "https_authentication"
	effectSSHAuth                   = "ssh_authentication"
	effectNetwork                   = "network"
	effectRemoteAuth                = "remote_baseline_authentication_failed"
	effectRemoteUnreadable          = "remote_baseline_unreadable"
	effectRedirectRefused           = "remote_advertisement_redirect_refused"
	effectRedirectPolicyUnavailable = "remote_advertisement_redirect_policy_unavailable"
)

var effectRedirectStatus = regexp.MustCompile(`^fatal: unable to access 'https?://.*': The requested URL returned error: 3[0-9][0-9]$`)

func classifyEffectAdvertisement(stderr string) string {
	for line := range strings.SplitSeq(stderr, "\n") {
		switch {
		case effectRedirectStatus.MatchString(line):
			return effectRedirectRefused
		case (strings.HasPrefix(line, "fatal: could not read Username for 'https://") || strings.HasPrefix(line, "fatal: could not read Password for 'https://")) && strings.HasSuffix(line, "': terminal prompts disabled"),
			strings.HasPrefix(line, "fatal: Authentication failed for 'https://") && strings.HasSuffix(line, "'"),
			strings.HasPrefix(line, "fatal: unable to access 'https://") && strings.HasSuffix(line, "The requested URL returned error: 401"):
			return effectHTTPSAuth
		case strings.Contains(line, ": Permission denied (publickey") && strings.HasSuffix(line, ")."):
			return effectSSHAuth
		case strings.HasPrefix(line, "ssh: connect to host ") && (strings.HasSuffix(line, "Network is unreachable") || strings.HasSuffix(line, "Connection refused") || strings.HasSuffix(line, "Connection timed out")),
			strings.HasPrefix(line, "ssh: Could not resolve hostname "),
			strings.HasPrefix(line, "fatal: unable to access 'https://") && (strings.Contains(line, "': Could not resolve host: ") || strings.Contains(line, "': Failed to connect to ")):
			return effectNetwork
		}
	}
	return ""
}

var effectOperatorRemoteName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func effectRemoteLocator(name string, ordinal, position int, push bool) string {
	label := fmt.Sprintf("configured remote #%d", ordinal)
	if effectOperatorRemoteName.MatchString(name) {
		label = fmt.Sprintf("remote %q", name)
	}
	verb := "fetch"
	if push {
		verb = "push"
	}
	return fmt.Sprintf("%s (%s URL #%d)", label, verb, position)
}

type effectEndpointFailure struct {
	locator string
	err     error
}

func (f *effectEndpointFailure) Unwrap() error { return f.err }

// redirectPolicy reports a refusal by the observer's own redirect policy,
// which outranks a generic unreadable remote when several destinations fail.
func (f *effectEndpointFailure) redirectPolicy() bool {
	r := f.reason()
	return r == effectRedirectRefused || r == effectRedirectPolicyUnavailable
}

func (f *effectEndpointFailure) reason() string {
	var git *GitObservationError
	if errors.As(f.err, &git) {
		switch git.refFailure {
		case effectHTTPSAuth, effectSSHAuth:
			return effectRemoteAuth
		case effectRedirectRefused, effectRedirectPolicyUnavailable:
			return git.refFailure
		}
	}
	return effectRemoteUnreadable
}

// Use the selected endpoint's cause when available. For other phases, only a
// deadline in the error chain identifies a class.
func effectErrorClass(endpoint *effectEndpointFailure, err error) ExternalEffectErrorClass {
	if endpoint != nil {
		err = endpoint.err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ExternalEffectErrorDeadline
	}
	if endpoint == nil {
		return ""
	}
	if errors.Is(err, errEffectAdvertisementInvalid) {
		return ExternalEffectErrorInvalidAdvertisement
	}
	var git *GitObservationError
	if errors.As(err, &git) {
		if git.Status == "output_limit" {
			return ExternalEffectErrorOutputLimit
		}
		switch git.refFailure {
		case effectHTTPSAuth, effectSSHAuth:
			return ExternalEffectErrorAuthentication
		case effectNetwork:
			return ExternalEffectErrorNetwork
		case effectRedirectRefused:
			return ExternalEffectErrorRedirectRefused
		case effectRedirectPolicyUnavailable:
			return ExternalEffectErrorRedirectPolicyUnavailable
		}
	}
	return ""
}

func (f *effectEndpointFailure) Error() string {
	guidance := "Verify that the Weft host can read this remote noninteractively."
	var git *GitObservationError
	switch class := effectErrorClass(f, nil); {
	case class == ExternalEffectErrorDeadline:
		guidance = "The remote advertisement timed out. Check the remote's response time and advertisement size."
	case class == ExternalEffectErrorInvalidAdvertisement:
		guidance = "The remote sent an invalid reference advertisement containing malformed, ambiguous or invalid reference names."
	case class == ExternalEffectErrorOutputLimit:
		guidance = "The remote advertisement exceeded the observation time or size budget. Check the remote's response time and advertisement size."
	case errors.As(f.err, &git):
		switch git.refFailure {
		case effectHTTPSAuth:
			guidance = "Configure a credential helper for this remote in the operator's global or system Git configuration and verify that it can read the remote noninteractively."
		case effectSSHAuth:
			guidance = "Configure an authorized SSH key for this remote and verify that it can read the remote noninteractively."
		case effectNetwork:
			guidance = "Check network access from the Weft host to this remote and retry."
		case effectRedirectRefused:
			guidance = "The observer refused an HTTP redirect. Configure the final destination URL."
		case effectRedirectPolicyUnavailable:
			guidance = "The observer could not establish its HTTP redirect policy from the effective Git configuration."
		}
	}
	return "Cannot read " + f.locator + ". " + guidance
}

func selectEffectEndpoint(err error) *effectEndpointFailure {
	switch e := err.(type) {
	case *effectEndpointFailure:
		return e
	case interface{ Unwrap() []error }:
		var first *effectEndpointFailure
		for _, cause := range e.Unwrap() {
			found := selectEffectEndpoint(cause)
			if found != nil {
				if found.reason() == effectRemoteAuth {
					return found
				}
				if first == nil || (found.redirectPolicy() && !first.redirectPolicy()) {
					first = found
				}
			}
		}
		return first
	case interface{ Unwrap() error }:
		return selectEffectEndpoint(e.Unwrap())
	}
	return nil
}

func effectRefusalDiagnostic(e ExternalEffectEvidence, code string, err error) string {
	message := e.diagnosticWithRef(code)
	if endpoint := selectEffectEndpoint(err); endpoint != nil {
		message += ". " + endpoint.Error()
	}
	if e.ErrorClass != "" {
		message += " error_class=" + string(e.ErrorClass)
	}
	return message + e.ObservationFailureDiagnostic()
}
