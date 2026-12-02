package client

import "encoding/json"

// mergeRawFields overlays incoming raw JSON fields onto existing ones. An
// update restates only the fields its caller owns, so fields written by other
// clients — client-specific custom keys, or top-level fields this revision
// does not interpret — must survive by being carried over from the previously
// folded content. Incoming values win on a conflict, since a caller that names
// one is deliberately restating it.
func mergeRawFields(existing, incoming map[string]json.RawMessage) map[string]json.RawMessage {
	if len(existing) == 0 {
		return incoming
	}
	out := make(map[string]json.RawMessage, len(existing)+len(incoming))
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range incoming {
		out[k] = v
	}
	return out
}
