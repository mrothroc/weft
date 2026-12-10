package model

import internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

var (
	ErrNotFound           = internalmodel.ErrNotFound
	ErrConflict           = internalmodel.ErrConflict
	ErrInvalid            = internalmodel.ErrInvalid
	ErrUnauthorized       = internalmodel.ErrUnauthorized
	ErrServiceUnavailable = internalmodel.ErrServiceUnavailable
	ErrForbidden          = internalmodel.ErrForbidden
	ErrQueued             = internalmodel.ErrQueued
)
