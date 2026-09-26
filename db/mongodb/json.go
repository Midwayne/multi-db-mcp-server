package mongodb

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func parseMap(raw string, empty bson.M) (bson.M, error) {
	if raw == "" {
		return empty, nil
	}
	var m bson.M
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func parseDocuments(raw string) ([]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("documents are required")
	}
	if raw[0] == '[' {
		var docs []any
		if err := json.Unmarshal([]byte(raw), &docs); err != nil {
			return nil, fmt.Errorf("invalid documents array: %w", err)
		}
		if len(docs) == 0 {
			return nil, fmt.Errorf("documents array is empty")
		}
		return docs, nil
	}
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("invalid document: %w", err)
	}
	return []any{doc}, nil
}

func toAny(docs []bson.M) []any {
	out := make([]any, len(docs))
	for i, d := range docs {
		out[i] = d
	}
	return out
}
