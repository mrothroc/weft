package app

import (
	"log/slog"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// questToolName is the catalog name of the interactive quest tool that the
// mirror decorator wraps. The interactive surface itself stays the weft-local
// proxy; only this name is decorated.
const questToolName = "quest"

// buildQuestMirror constructs the quest activity-mirroring firer + strand id
// for the runtime, or (nil, "") when mirroring is not applicable.
//
// Mirroring requires a cloud-capable runtime (canCloud) and a project root to
// resolve/persist the neutral strand id — the same gate the pre-#703 async
// dispatcher used. A strand-id failure disables mirroring rather than failing
// boot; the quest tool then runs undecorated.
func buildQuestMirror(canCloud bool, projectRoot string, router *plugin.ComponentRouter) (mcp.QuestFirer, string) {
	if !canCloud || projectRoot == "" || router == nil {
		return nil, ""
	}
	strandID, err := mcp.ReadOrCreateStrandID(projectRoot)
	if err != nil {
		slog.Warn("quest mirror disabled: could not read/create strand id", "error", err)
		return nil, ""
	}
	return mcp.NewRouterQuestFirer(router), strandID
}

// decorateQuestMirror wraps the quest tool in the supplied plugin-tool slice
// with a QuestMirrorTool. It is a no-op pass-through when firer is nil (the
// non-cloud runtime), and only the tool named "quest" is wrapped — every other
// proxy tool is returned unchanged. Applied identically on initial load and on
// the ownership-flip refresh path so the catalog stays consistent.
func decorateQuestMirror(tools []mcp.Tool, firer mcp.QuestFirer, strandID string) []mcp.Tool {
	if firer == nil || len(tools) == 0 {
		return tools
	}
	for i, t := range tools {
		if t == nil || t.Definition().Name != questToolName {
			continue
		}
		// Avoid double-wrapping if a refresh ever re-decorates an already
		// decorated tool.
		if _, already := t.(*mcp.QuestMirrorTool); already {
			continue
		}
		tools[i] = mcp.NewQuestMirrorTool(t, firer, strandID)
	}
	return tools
}
