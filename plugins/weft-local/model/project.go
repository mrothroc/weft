// Package model — project types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type Project = internalmodel.Project
type CreateProject = internalmodel.CreateProject
type UpdateProject = internalmodel.UpdateProject
