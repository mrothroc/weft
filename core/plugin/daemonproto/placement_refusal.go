package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	CodePlacementUnregistered      = "PLACEMENT_UNREGISTERED"
	CodePlacementProviderDisabled  = "PLACEMENT_PROVIDER_DISABLED"
	CodePlacementProviderRefused   = "PLACEMENT_PROVIDER_REFUSED"
	CodePlacementTaskOwnerMismatch = "PLACEMENT_TASK_OWNER_MISMATCH"
	CodePlacementWorkspaceExpired  = "PLACEMENT_WORKSPACE_EXPIRED"
	MaxPlacementRefusalDetailBytes = 4096
)

// PlacementProviderDisabledReason is the host's bounded availability diagnosis.
type PlacementProviderDisabledReason string

const (
	PlacementProviderInactive     PlacementProviderDisabledReason = "inactive"
	PlacementProviderAmbiguous    PlacementProviderDisabledReason = "ambiguous"
	PlacementProviderUntrusted    PlacementProviderDisabledReason = "untrusted"
	PlacementProviderIncompatible PlacementProviderDisabledReason = "incompatible"
)

type UnregisteredPlacementError struct {
	Placement string `json:"placement"`
}

func (*UnregisteredPlacementError) Error() string     { return "placement is unregistered" }
func (*UnregisteredPlacementError) ErrorCode() string { return CodePlacementUnregistered }

type DisabledPlacementProviderError struct {
	Placement string                          `json:"placement"`
	Reason    PlacementProviderDisabledReason `json:"reason"`
}

func (*DisabledPlacementProviderError) Error() string     { return "placement provider is unavailable" }
func (*DisabledPlacementProviderError) ErrorCode() string { return CodePlacementProviderDisabled }

type PlacementProviderRefusalError struct {
	Placement       string         `json:"placement"`
	ProviderCode    string         `json:"provider_code"`
	Retryable       bool           `json:"retryable"`
	ProviderDetails map[string]any `json:"provider_details,omitempty"`
}

func (*PlacementProviderRefusalError) Error() string     { return "placement provider refused admission" }
func (*PlacementProviderRefusalError) ErrorCode() string { return CodePlacementProviderRefused }

type PlacementOwnerMismatchError struct {
	Placement string `json:"placement"`
	TaskOwner string `json:"task_owner,omitempty"`
}

func (*PlacementOwnerMismatchError) Error() string     { return "placement provider and task owner differ" }
func (*PlacementOwnerMismatchError) ErrorCode() string { return CodePlacementTaskOwnerMismatch }

type WorkspaceAdmissionExpiredError struct{ PlacementTerminalReceiptParams }

func (*WorkspaceAdmissionExpiredError) Error() string {
	return "accepted placement workspace deadline expired"
}
func (*WorkspaceAdmissionExpiredError) ErrorCode() string { return CodePlacementWorkspaceExpired }

type placementMismatchDetails struct {
	PlacementOwnerMismatchError
	Retryable *bool `json:"retryable"`
}

type workspaceExpiredDetails struct {
	WorkspaceAdmissionExpiredError
	Retryable *bool `json:"retryable"`
}

var (
	providerCodePattern      = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	providerDetailKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// EncodePlacementError prepares an error for the corresponding wire surface.
// Resolution errors are host-owned; providers may emit only a provider refusal
// or a bound workspace expiry on the respective method.
func EncodePlacementError(err error) (*transport.ProtocolError, error) {
	type coded interface {
		error
		ErrorCode() string
	}
	var wire any
	var subject coded
	retryable := false
	switch p := err.(type) {
	case *UnregisteredPlacementError:
		subject, wire = p, p
	case *DisabledPlacementProviderError:
		subject, wire = p, p
	case *PlacementProviderRefusalError:
		if p == nil || !validProviderDetailInput(p.ProviderDetails) {
			return nil, invalidPlacementError()
		}
		subject, wire = p, p
	case *PlacementOwnerMismatchError:
		if p == nil {
			return nil, invalidPlacementError()
		}
		subject, wire = p, placementMismatchDetails{*p, &retryable}
	case *WorkspaceAdmissionExpiredError:
		if p == nil {
			return nil, invalidPlacementError()
		}
		subject, wire = p, workspaceExpiredDetails{*p, &retryable}
	default:
		return nil, invalidPlacementError()
	}
	raw, marshalErr := json.Marshal(wire)
	if marshalErr != nil || len(raw) > MaxPlacementRefusalDetailBytes {
		return nil, invalidPlacementError()
	}
	pe := &transport.ProtocolError{Code: subject.ErrorCode(), Message: subject.Error()}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&pe.Details) != nil || pe.Details == nil {
		return nil, invalidPlacementError()
	}
	switch p := err.(type) {
	case *PlacementProviderRefusalError:
		if _, err := decodeProviderRefusalDetails(raw, p.Placement); err != nil {
			return nil, err
		}
	case *WorkspaceAdmissionExpiredError:
		if !validPlacementReceiptIdentity(p.PlacementTerminalReceiptParams) {
			return nil, invalidPlacementError()
		}
	default:
		placement, _ := pe.Details["placement"].(string)
		if _, err := DecodePlacementResolutionError(pe, placement); err != nil {
			return nil, err
		}
	}
	return pe, nil
}

// DecodePlacementResolutionError handles host-produced resolution outcomes.
// Never use this decoder to interpret a reply from a placement provider.
func DecodePlacementResolutionError(pe *transport.ProtocolError, expected string) (error, error) {
	if pe == nil || !validPlacementText(expected, 63) {
		return nil, invalidPlacementError()
	}
	raw, err := json.Marshal(pe.Details)
	if err != nil || len(raw) > MaxPlacementRefusalDetailBytes {
		return nil, invalidPlacementError()
	}
	switch pe.Code {
	case CodePlacementUnregistered:
		var p UnregisteredPlacementError
		if DecodeClosed(raw, &p) == nil && p.Placement == expected {
			return &p, nil
		}
	case CodePlacementProviderDisabled:
		var p DisabledPlacementProviderError
		if DecodeClosed(raw, &p) == nil && p.Placement == expected && validDisabledReason(p.Reason) {
			return &p, nil
		}
	case CodePlacementTaskOwnerMismatch:
		var p placementMismatchDetails
		if DecodeClosed(raw, &p) == nil && p.Placement == expected && coreplugin.ValidPlacementName(expected) &&
			p.Retryable != nil && !*p.Retryable && (p.TaskOwner == "" || validPlacementText(p.TaskOwner, 512)) {
			return &p.PlacementOwnerMismatchError, nil
		}
	}
	return nil, invalidPlacementError()
}

func validDisabledReason(reason PlacementProviderDisabledReason) bool {
	switch reason {
	case PlacementProviderInactive, PlacementProviderAmbiguous, PlacementProviderUntrusted, PlacementProviderIncompatible:
		return true
	}
	return false
}

// DecodePlacementProviderRefusal accepts an authenticated enqueue reply either
// with its captured original (whose details, including whitespace, count toward
// the cap) or after host ingress has validated and consumed that original.
func DecodePlacementProviderRefusal(pe *transport.ProtocolError, expected string) (*PlacementProviderRefusalError, error) {
	var refusal *PlacementProviderRefusalError
	if !validatePlacementErrorOriginal(pe, CodePlacementProviderRefused, func(raw json.RawMessage) bool {
		var err error
		refusal, err = decodeProviderRefusalDetails(raw, expected)
		return err == nil
	}) {
		return nil, invalidPlacementError()
	}
	return refusal, nil
}

// DecodeWorkspaceAdmissionExpired accepts an authenticated post-acceptance
// upload reply for the exact accepted run, before or after host ingress.
func DecodeWorkspaceAdmissionExpired(pe *transport.ProtocolError, expected PlacementTerminalReceiptParams) (*WorkspaceAdmissionExpiredError, error) {
	var p workspaceExpiredDetails
	if !validatePlacementErrorOriginal(pe, CodePlacementWorkspaceExpired, func(raw json.RawMessage) bool {
		return DecodeClosed(raw, &p) == nil && p.Retryable != nil && !*p.Retryable && samePlacementReceiptIdentity(p.PlacementTerminalReceiptParams, expected)
	}) {
		return nil, invalidPlacementError()
	}
	return &p.WorkspaceAdmissionExpiredError, nil
}

func validatePlacementErrorOriginal(pe *transport.ProtocolError, code string, check func(json.RawMessage) bool) bool {
	if pe == nil || pe.Code != code {
		return false
	}
	safe := &transport.ProtocolError{Code: pe.Code, Details: pe.Details}
	checked := false
	pe.CopyValidatedErrorEvidence(safe, func(raw []byte, id string) bool {
		var response struct {
			Type      string          `json:"type"`
			RequestID string          `json:"request_id"`
			Result    json.RawMessage `json:"result,omitempty"`
			Error     struct {
				Code    string          `json:"code"`
				Message string          `json:"message"`
				Details json.RawMessage `json:"details"`
			} `json:"error"`
		}
		if jsonstrict.Decode(raw, &response, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)) != nil ||
			response.Type != transport.TypeResponse || response.RequestID != id || response.Error.Code != code || strings.TrimSpace(response.Error.Message) == "" ||
			(len(response.Result) > 0 && !bytes.Equal(response.Result, []byte("null"))) || len(response.Error.Details) > MaxPlacementRefusalDetailBytes {
			return false
		}
		checked = check(response.Error.Details)
		return checked
	})
	if !safe.HasValidatedErrorEvidence() {
		return false
	}
	if checked {
		return true
	}
	// The host ingress sanitizer has already consumed the original under its
	// strict envelope validator (duplicate and case-folded keys refused) and kept
	// only digest-bound evidence. Apply the same closed checks to the validated
	// details; the size cap is measured on their compact encoding.
	details, err := json.Marshal(safe.Details)
	return err == nil && len(details) <= MaxPlacementRefusalDetailBytes && check(details)
}

func invalidPlacementError() error { return errors.New("invalid or unauthenticated placement outcome") }

func validPlacementText(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func decodeProviderRefusalDetails(raw json.RawMessage, expected string) (*PlacementProviderRefusalError, error) {
	var p struct {
		Placement       string          `json:"placement"`
		ProviderCode    string          `json:"provider_code"`
		Retryable       *bool           `json:"retryable"`
		ProviderDetails json.RawMessage `json:"provider_details,omitempty"`
	}
	if !utf8.Valid(raw) || jsonstrict.Decode(raw, &p, jsonstrict.WithMaxBytes(MaxPlacementRefusalDetailBytes)) != nil || !coreplugin.ValidPlacementName(expected) ||
		p.Placement != expected || !providerCodePattern.MatchString(p.ProviderCode) || p.Retryable == nil {
		return nil, invalidPlacementError()
	}
	detail, ok := decodeProviderDetailMap(p.ProviderDetails)
	if !ok {
		return nil, invalidPlacementError()
	}
	return &PlacementProviderRefusalError{Placement: p.Placement, ProviderCode: p.ProviderCode, Retryable: *p.Retryable, ProviderDetails: detail}, nil
}

func decodeProviderDetailMap(raw json.RawMessage) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > 8 {
		return nil, false
	}
	decoded := make(map[string]any, len(entries))
	for key, value := range entries {
		if !providerDetailKeyPattern.MatchString(key) {
			return nil, false
		}
		var parsed any
		switch value[0] {
		case '"':
			var item string
			if json.Unmarshal(value, &item) != nil || !validProviderDetailString(item) {
				return nil, false
			}
			parsed = item
		case '[':
			var items []*string
			if json.Unmarshal(value, &items) != nil || len(items) > 16 {
				return nil, false
			}
			list := make([]string, 0, len(items))
			for _, item := range items {
				if item == nil || !validProviderDetailString(*item) {
					return nil, false
				}
				list = append(list, *item)
			}
			parsed = list
		case 't', 'f':
			parsed = string(value) == "true"
		default:
			n, err := strconv.ParseInt(string(value), 10, 32)
			if err != nil {
				return nil, false
			}
			parsed = int32(n)
		}
		decoded[key] = parsed
	}
	return decoded, true
}

func validProviderDetailString(text string) bool {
	return len(text) <= 128 && utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}

// Check Go values before marshaling, which can turn byte slices into strings,
// invalid UTF-8 into replacement characters, and whole floats into integers.
func validProviderDetailInput(details map[string]any) bool {
	if len(details) > 8 {
		return false
	}
	for key, value := range details {
		if !providerDetailKeyPattern.MatchString(key) {
			return false
		}
		switch v := value.(type) {
		case string:
			if !validProviderDetailString(v) {
				return false
			}
		case []string:
			if v == nil || len(v) > 16 {
				return false
			}
			for _, item := range v {
				if !validProviderDetailString(item) {
					return false
				}
			}
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		default:
			return false
		}
	}
	return true
}
