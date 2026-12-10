package pluginadapter

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/model"
)

type helperTaggedPayload struct {
	Name   string            `json:"name"`
	Count  int               `json:"count"`
	Active bool              `json:"active"`
	Labels []string          `json:"labels"`
	Meta   map[string]string `json:"meta"`
}

func TestMarshalBodyWithExpectedUpdatedAt(t *testing.T) {
	expected := time.Date(2026, 6, 11, 12, 34, 56, 789012345, time.UTC)
	payload := helperTaggedPayload{
		Name:   "payload",
		Count:  7,
		Active: true,
		Labels: []string{"one", "two"},
		Meta:   map[string]string{"scope": "test", "owner": "pluginadapter"},
	}

	tests := []struct {
		name                string
		value               any
		expected            *time.Time
		wantErr             bool
		wantPlainEqual      bool
		wantExpectedField   bool
		wantFieldsPreserved bool
	}{
		{
			name:           "nil expected returns plain JSON",
			value:          payload,
			wantPlainEqual: true,
		},
		{
			name: "non-nil expected injects RFC3339Nano field",
			value: struct {
				Title string `json:"title"`
			}{Title: "update"},
			expected:          &expected,
			wantExpectedField: true,
		},
		{
			name:    "invalid marshal value returns error",
			value:   func() {},
			wantErr: true,
		},
		{
			name:                "splice preserves existing tagged fields",
			value:               payload,
			expected:            &expected,
			wantExpectedField:   true,
			wantFieldsPreserved: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := marshalBodyWithExpectedUpdatedAt(tt.value, tt.expected)
			if tt.wantErr {
				if err == nil {
					t.Fatal("marshalBodyWithExpectedUpdatedAt returned nil error")
				}
				return
			}
			if err != nil {
				t.Fatalf("marshalBodyWithExpectedUpdatedAt: %v", err)
			}

			plain, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatalf("json.Marshal plain value: %v", err)
			}
			if tt.wantPlainEqual && !bytes.Equal(got, plain) {
				t.Fatalf("got %s, want plain JSON %s", got, plain)
			}

			gotObj := mustRawObject(t, got)
			if _, ok := gotObj["expected_updated_at"]; ok != tt.wantExpectedField {
				t.Fatalf("expected_updated_at presence = %v, want %v", ok, tt.wantExpectedField)
			}
			if tt.wantExpectedField {
				var stamp string
				if err := json.Unmarshal(gotObj["expected_updated_at"], &stamp); err != nil {
					t.Fatalf("expected_updated_at is not a JSON string: %v", err)
				}
				if stamp != tt.expected.Format(time.RFC3339Nano) {
					t.Fatalf("expected_updated_at = %q, want %q", stamp, tt.expected.Format(time.RFC3339Nano))
				}
				parsed, err := time.Parse(time.RFC3339Nano, stamp)
				if err != nil {
					t.Fatalf("expected_updated_at not RFC3339Nano: %v", err)
				}
				if !parsed.Equal(*tt.expected) {
					t.Fatalf("expected_updated_at parsed as %s, want same instant as %s", parsed, tt.expected)
				}
			}
			if tt.wantFieldsPreserved {
				plainObj := mustRawObject(t, plain)
				delete(gotObj, "expected_updated_at")
				if !reflect.DeepEqual(gotObj, plainObj) {
					t.Fatalf("fields after splice = %#v, want %#v", gotObj, plainObj)
				}
			}
		})
	}
}

func TestMarshalBodyWithExpectedUpdatedAt_ByteIdentityWithOldUpdateHelpers(t *testing.T) {
	expected := time.Date(2026, 6, 11, 12, 34, 56, 789012345, time.UTC)
	reviewedAt := time.Date(2026, 6, 10, 9, 8, 7, 654321000, time.UTC)

	taskPopulated := model.UpdateTaskData{
		Title:              helperStringPtr("Centralize OCC helper"),
		Description:        helperStringPtr("Remove duplicate timestamp marshal code"),
		AcceptanceCriteria: helperStringPtr("Task and design update bodies remain byte-identical"),
		Priority:           helperStringPtr("high"),
		AssignedTo:         helperStringPtr("agent-one"),
		LockedBy:           helperStringPtr("worker-42"),
		EpicID:             helperStringPtr("epic-1"),
		JourneyID:          helperStringPtr("journey-1"),
		ReleaseID:          helperStringPtr("release-1"),
		EstimatedHours:     helperFloat64Ptr(3.75),
	}
	taskWithExpected := taskPopulated
	taskWithExpected.ExpectedUpdatedAt = &expected

	designStatus := string(model.DesignStatusApproved)
	designPopulated := model.UpdateDesign{
		Content:    helperStringPtr("Design body"),
		Status:     &designStatus,
		Approver:   helperStringPtr("reviewer@example.com"),
		ReviewedAt: &reviewedAt,
	}
	designWithExpected := designPopulated
	designWithExpected.ExpectedUpdatedAt = &expected

	t.Run("task update data", func(t *testing.T) {
		cases := []struct {
			name string
			body model.UpdateTaskData
		}{
			{name: "zero nil expected", body: model.UpdateTaskData{}},
			{name: "populated nil expected", body: taskPopulated},
			{name: "populated non-nil expected", body: taskWithExpected},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				want, err := oldMarshalUpdateTaskBody(tc.body)
				if err != nil {
					t.Fatalf("oldMarshalUpdateTaskBody: %v", err)
				}
				got, err := marshalBodyWithExpectedUpdatedAt(tc.body, tc.body.ExpectedUpdatedAt)
				if err != nil {
					t.Fatalf("marshalBodyWithExpectedUpdatedAt: %v", err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("got %s, want byte-identical old output %s", got, want)
				}
			})
		}
	})

	t.Run("design update data", func(t *testing.T) {
		cases := []struct {
			name string
			body model.UpdateDesign
		}{
			{name: "zero nil expected", body: model.UpdateDesign{}},
			{name: "populated nil expected", body: designPopulated},
			{name: "populated non-nil expected", body: designWithExpected},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				want, err := oldMarshalUpdateDesignBody(tc.body)
				if err != nil {
					t.Fatalf("oldMarshalUpdateDesignBody: %v", err)
				}
				got, err := marshalBodyWithExpectedUpdatedAt(tc.body, tc.body.ExpectedUpdatedAt)
				if err != nil {
					t.Fatalf("marshalBodyWithExpectedUpdatedAt: %v", err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("got %s, want byte-identical old output %s", got, want)
				}
			})
		}
	})
}

func oldMarshalUpdateTaskBody(p model.UpdateTaskData) (json.RawMessage, error) {
	base, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if p.ExpectedUpdatedAt == nil {
		return base, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(base, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	stamp, err := json.Marshal(p.ExpectedUpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	obj["expected_updated_at"] = stamp
	return json.Marshal(obj)
}

func oldMarshalUpdateDesignBody(p model.UpdateDesign) (json.RawMessage, error) {
	base, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if p.ExpectedUpdatedAt == nil {
		return base, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(base, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	stamp, err := json.Marshal(p.ExpectedUpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	obj["expected_updated_at"] = stamp
	return json.Marshal(obj)
}

func mustRawObject(t *testing.T, data json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("unmarshal object from %s: %v", data, err)
	}
	return obj
}

func helperStringPtr(v string) *string {
	return &v
}

func helperFloat64Ptr(v float64) *float64 {
	return &v
}
