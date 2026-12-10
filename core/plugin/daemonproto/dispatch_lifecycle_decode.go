package daemonproto

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
)

type LifecycleValidationExtension func(value any) (valid, handled bool)

func decodeLifecycle[T any](raw []byte) (T, error) { return DecodeLifecycle[T](raw, nil) }
func DecodeLifecycle[T any](raw json.RawMessage, extension LifecycleValidationExtension) (p T, err error) {
	if e := jsonstrict.Decode(raw, &p, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); e != nil {
		rule := "conversion"
		if strict, ok := e.(*jsonstrict.Error); ok {
			rule = strict.Rule
		}
		return p, LifecycleInvalid(rule)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return p, LifecycleInvalid("required_field")
	}
	if !completeLifecycleFields(value, reflect.TypeOf(p)) {
		return p, LifecycleInvalid("required_field")
	}
	valid, handled := false, false
	if extension != nil {
		valid, handled = extension(p)
	}
	if !handled {
		valid = ValidateLifecycle(p)
	}
	if !valid {
		return p, LifecycleInvalid("lifecycle_shape")
	}
	return p, nil
}

// Required presence follows the canonical DTO tags, including nested unions;
// optional means omitted, never an explicit null. No input key/path is rendered.
func completeLifecycleFields(value any, t reflect.Type) bool {
	if value == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		object, ok := value.(map[string]any)
		if !ok {
			return true
		} // Scalar custom representations, including time.
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			if !field.IsExported() {
				continue
			}
			if field.Anonymous && field.Tag.Get("json") == "" {
				if !completeLifecycleFields(value, field.Type) {
					return false
				}
				continue
			}
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			child, exists := object[name]
			// Existing executor/gate evidence canonically encodes absent lists,
			// maps and raw task specs as null. Authority fields and union selectors
			// retain required-presence/non-null validation; the strict JSON decoder
			// above still owns canonical keys and duplicate detection in this evidence.
			evidence := t.PkgPath() == "wefthq.dev/weft/core/executor" || t.PkgPath() == "wefthq.dev/weft/core/gate"
			if evidence && exists && child == nil && (field.Type.Kind() == reflect.Slice || field.Type.Kind() == reflect.Map) {
				continue
			}

			if !exists {
				if options == "omitempty" {
					continue
				}
				return false
			}
			if !completeLifecycleFields(child, field.Type) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		if values, ok := value.([]any); ok {
			for _, child := range values {
				if !completeLifecycleFields(child, t.Elem()) {
					return false
				}
			}
		}
	case reflect.Map:
		if values, ok := value.(map[string]any); ok {
			for _, child := range values {
				if !completeLifecycleFields(child, t.Elem()) {
					return false
				}
			}
		}
	}
	return true
}

func LifecycleInvalid(rule string) error {
	e := ErrorWithKind(CodeInvalidParams, "dispatch lifecycle payload refused", "strict_json_upgrade_required")
	e.Details["rule"] = rule
	return e
}
func DecodeDispatchLifecycleContractParams(raw json.RawMessage) (DispatchLifecycleContractParams, error) {
	return decodeLifecycle[DispatchLifecycleContractParams](raw)
}
func DecodeDispatchLifecycleContractResult(raw json.RawMessage) (DispatchLifecycleContractResult, error) {
	return decodeLifecycle[DispatchLifecycleContractResult](raw)
}
func DecodeDispatchLifecycleOpenParams(raw json.RawMessage) (DispatchLifecycleOpenParams, error) {
	return decodeLifecycle[DispatchLifecycleOpenParams](raw)
}
func DecodeDispatchLifecycleOpenResult(raw json.RawMessage) (DispatchLifecycleOpenResult, error) {
	return decodeLifecycle[DispatchLifecycleOpenResult](raw)
}
func DecodeDispatchLifecycleReadParams(raw json.RawMessage) (DispatchLifecycleReadParams, error) {
	return decodeLifecycle[DispatchLifecycleReadParams](raw)
}
func DecodeDispatchLifecycleReadResult(raw json.RawMessage) (DispatchLifecycleReadResult, error) {
	return decodeLifecycle[DispatchLifecycleReadResult](raw)
}
func DecodeDispatchLifecycleApplyParams(raw json.RawMessage) (DispatchLifecycleApplyParams, error) {
	return decodeLifecycle[DispatchLifecycleApplyParams](raw)
}
func DecodeDispatchLifecycleApplyResult(raw json.RawMessage) (DispatchLifecycleApplyResult, error) {
	return decodeLifecycle[DispatchLifecycleApplyResult](raw)
}
func DecodeDispatchLifecycleReceipt(raw json.RawMessage) (DispatchLifecycleReceipt, error) {
	return decodeLifecycle[DispatchLifecycleReceipt](raw)
}
func DecodeWorkSessionReserveParams(raw json.RawMessage) (WorkSessionReserveParams, error) {
	return decodeLifecycle[WorkSessionReserveParams](raw)
}
func DecodeWorkSessionReserveResult(raw json.RawMessage) (WorkSessionReserveResult, error) {
	return decodeLifecycle[WorkSessionReserveResult](raw)
}
func DecodeWorkSessionReleaseParams(raw json.RawMessage) (WorkSessionReleaseParams, error) {
	return decodeLifecycle[WorkSessionReleaseParams](raw)
}
func DecodeWorkSessionReleaseResult(raw json.RawMessage) (WorkSessionReleaseResult, error) {
	return decodeLifecycle[WorkSessionReleaseResult](raw)
}
