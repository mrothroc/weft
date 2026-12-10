// Package model — journey types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type Journey = internalmodel.Journey
type CreateJourney = internalmodel.CreateJourney
type UpdateJourney = internalmodel.UpdateJourney
