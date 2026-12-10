// Package model — epic types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type Epic = internalmodel.Epic
type CreateEpic = internalmodel.CreateEpic
type UpdateEpic = internalmodel.UpdateEpic
