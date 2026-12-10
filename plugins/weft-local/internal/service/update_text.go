package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
)

// UpdateTextField binds a public text parameter to its typed update field.
type UpdateTextField struct {
	Name      string
	Value     **string
	Nested    *string // Optional second spelling inside tasks.update_fields.
	Clearable bool
}

// ApplyTextUpdate validates all supplied text and clear intent before applying
// any clears. Non-blank strings pass through byte for byte.
func ApplyTextUpdate(clear []string, fields ...UpdateTextField) error {
	for _, field := range fields {
		for _, value := range []*string{*field.Value, field.Nested} {
			if value != nil && paramcontract.IsBlank(*value) {
				if field.Clearable {
					return fmt.Errorf("%s must be non-blank; use clear_fields to clear it: %w", field.Name, model.ErrInvalid)
				}
				return fmt.Errorf("%s must be non-blank: %w", field.Name, model.ErrInvalid)
			}
		}
	}

	var clears []**string
	for _, name := range clear {
		index := slices.IndexFunc(fields, func(field UpdateTextField) bool { return field.Name == name })
		if index < 0 || !fields[index].Clearable {
			return fmt.Errorf("clear_fields cannot clear %q: %w", name, model.ErrInvalid)
		}
		field := fields[index]
		if *field.Value != nil || field.Nested != nil {
			return fmt.Errorf("%s cannot be set and listed in clear_fields: %w", name, model.ErrInvalid)
		}
		if slices.Contains(clears, field.Value) {
			return fmt.Errorf("clear_fields lists %q more than once: %w", name, model.ErrInvalid)
		}
		clears = append(clears, field.Value)
	}
	for _, value := range clears {
		*value = new(string)
	}
	return nil
}

// LogTextClear records a successful clear for entities without status history.
// Call only after the store confirms the update.
func LogTextClear(ctx context.Context, entity, id string, fields []string) {
	if len(fields) != 0 {
		slog.InfoContext(ctx, "explicit text fields cleared", "entity_type", entity, "entity_id", id, "clear_fields", fields)
	}
}
