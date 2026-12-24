package server

import (
	"encoding/json"
	"errors"
	"strings"
)

// decodeOptionalEnabledPatch splits an optional boolean `enabled` field out of
// a JSON object patch. A missing key yields enabled == nil (preserve the live
// value); an explicit null or non-boolean value is rejected. The remaining
// object is re-marshaled so it can be unmarshaled into the service config.
func decodeOptionalEnabledPatch(rawBody []byte) ([]byte, *bool, error) {
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(rawBody, &raw); err != nil {
		return nil, nil, err
	}
	if raw == nil {
		return nil, nil, errors.New("request body must be a JSON object")
	}
	var enabled *bool
	if value, ok := raw["enabled"]; ok {
		if strings.TrimSpace(string(value)) == "null" {
			return nil, nil, errors.New("invalid `enabled` value")
		}
		var b bool
		if err := json.Unmarshal(value, &b); err != nil {
			return nil, nil, errors.New("invalid `enabled` value")
		}
		enabled = &b
		delete(raw, "enabled")
	}
	patch, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, err
	}
	return patch, enabled, nil
}
