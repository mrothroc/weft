package model

import internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

func GenerateID() (string, error) {
	return internalmodel.GenerateID()
}
