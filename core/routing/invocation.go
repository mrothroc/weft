package routing

import "encoding/json"

// wireInvocation is the on-the-wire envelope a host sends to the registry. It
// is the same byte-for-byte shape internal/plugin.toolInvocation and the
// cloud plugin's tools.toolInvocation use today, so existing transports can hand
// the registry their decoded params unchanged.
type wireInvocation struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}
