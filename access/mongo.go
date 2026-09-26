package access

import (
	"encoding/json"
	"fmt"
)

// ValidateMongoReadPipeline permits reviewed read stages only. Nested pipelines
// are checked too; literal documents and expressions are not treated as stages.
// mongo_aggregate is a read tool in every access mode.
func ValidateMongoReadPipeline(raw string) error {
	var pipeline []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &pipeline); err != nil {
		return fmt.Errorf("invalid pipeline: %w", err)
	}
	if pipeline == nil {
		return fmt.Errorf("pipeline must be a JSON array")
	}
	for _, stage := range pipeline {
		if len(stage) != 1 {
			return fmt.Errorf("each pipeline stage must have exactly one operator")
		}
		for name, body := range stage {
			switch name {
			case "$out", "$merge":
				return fmt.Errorf("mongo_aggregate only allows read pipelines; %s writes data", name)
			case "$lookup", "$unionWith":
				// $unionWith also accepts a collection name string.
				if name == "$unionWith" && len(body) > 0 && body[0] == '"' {
					continue
				}
				var options map[string]json.RawMessage
				if err := json.Unmarshal(body, &options); err != nil {
					return fmt.Errorf("invalid %s: %w", name, err)
				}
				if nested, ok := options["pipeline"]; ok {
					if err := ValidateMongoReadPipeline(string(nested)); err != nil {
						return err
					}
				}
			case "$facet":
				var facets map[string]json.RawMessage
				if err := json.Unmarshal(body, &facets); err != nil {
					return fmt.Errorf("invalid $facet: %w", err)
				}
				for _, nested := range facets {
					if err := ValidateMongoReadPipeline(string(nested)); err != nil {
						return err
					}
				}
			case "$addFields", "$bucket", "$bucketAuto", "$collStats", "$count",
				"$currentOp", "$densify", "$documents", "$fill", "$geoNear", "$graphLookup",
				"$group", "$indexStats", "$limit", "$listLocalSessions", "$listSessions",
				"$match", "$planCacheStats", "$project", "$redact", "$replaceRoot",
				"$replaceWith", "$sample", "$search", "$searchMeta", "$set",
				"$setWindowFields", "$skip", "$sort", "$sortByCount", "$unset",
				"$unwind", "$vectorSearch":
				// Reviewed read stages. Unknown stages must be reviewed before enabling.
			default:
				return fmt.Errorf("mongo_aggregate does not allow unrecognized stage %s", name)
			}
		}
	}
	return nil
}
