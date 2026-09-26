package postgres

import (
	"encoding/json"
	"fmt"
)

func parseParams(raw string) ([]any, error) {
	if raw == "" {
		return nil, nil
	}
	var params []any
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		return nil, fmt.Errorf("invalid params JSON array: %w", err)
	}
	for i, v := range params {
		params[i] = normalizeParam(v)
	}
	return params, nil
}

func normalizeParam(v any) any {
	switch t := v.(type) {
	case float64:
		if t == float64(int64(t)) {
			return int64(t)
		}
		return t
	default:
		return v
	}
}
