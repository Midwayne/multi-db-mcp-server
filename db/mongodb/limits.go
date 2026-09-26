package mongodb

import (
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func clampLimit(limit, max int) int {
	if max <= 0 {
		return limit
	}
	if limit <= 0 || limit > max {
		return max
	}
	return limit
}

func limitPipeline(pipeline []bson.M, max int) []bson.M {
	if max <= 0 {
		return pipeline
	}
	// Ask the server for one extra document to detect truncation without
	// materializing an unbounded cursor in the MCP process.
	fetchLimit := max
	if fetchLimit < math.MaxInt {
		fetchLimit++
	}
	return append(pipeline, bson.M{"$limit": int64(fetchLimit)})
}
