package pluginserver

import "wefthq.dev/weft/plugins/weft-local/internal/operator"

func localOperatorPrincipal() (string, bool) {
	return operator.Principal(processHoldReleaseEUID())
}
