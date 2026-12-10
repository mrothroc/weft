package queuecontract

import "encoding/json"

// BuildHydrationContext copies selected input into the neutral hydrator vocabulary.
func BuildHydrationContext(item WorkItem) map[string]any {
	payloadCopy := append(json.RawMessage(nil), item.Payload...)
	contextMap := map[string]any{
		"work_item_key":      item.Key,
		"work_item_kind":     item.Kind,
		"work_item_priority": item.Priority,
		"work_item_payload":  payloadCopy,
	}
	if item.Engine != "" {
		contextMap["work_item_engine"] = item.Engine
	}

	metadata := make(map[string]string, len(item.Metadata))
	for key, value := range item.Metadata {
		metadata[key] = value
	}
	contextMap["work_item_metadata"] = metadata

	return contextMap
}
