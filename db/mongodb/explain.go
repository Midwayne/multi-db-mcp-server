package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dbmcp/access"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ExplainRequest is a find (filter, sort, projection) or an aggregation
// (pipeline) to plan. Exactly one form is used.
type ExplainRequest struct {
	DBName     string
	Collection string
	Filter     string
	Sort       string
	Projection string
	Pipeline   string
}

// Explain returns the query planner's chosen plan for a find or aggregate.
// It uses queryPlanner verbosity, so the query is planned and never run.
func (a *Adapter) Explain(ctx context.Context, req ExplainRequest) (bson.M, error) {
	if !a.Access().Allows(access.OpRead) {
		return nil, fmt.Errorf("%s", a.Access().DenyMessage(access.OpRead))
	}

	coll, err := a.collection(req.DBName, req.Collection)
	if err != nil {
		return nil, err
	}

	inner, err := explainTarget(req)
	if err != nil {
		return nil, err
	}

	cmd := bson.D{{Key: "explain", Value: inner}, {Key: "verbosity", Value: "queryPlanner"}}

	var out bson.M
	if err := coll.Database().RunCommand(ctx, cmd).Decode(&out); err != nil {
		return nil, err
	}

	return out, nil
}

func explainTarget(req ExplainRequest) (bson.D, error) {
	hasFind := req.Filter != "" || req.Sort != "" || req.Projection != ""
	if strings.TrimSpace(req.Pipeline) != "" {
		if hasFind {
			return nil, fmt.Errorf("pass either pipeline or filter/sort/projection, not both")
		}

		return explainAggregate(req)
	}

	return explainFind(req)
}

func explainAggregate(req ExplainRequest) (bson.D, error) {
	if err := access.ValidateMongoReadPipeline(req.Pipeline); err != nil {
		return nil, err
	}

	var pipeline []bson.M
	if err := json.Unmarshal([]byte(req.Pipeline), &pipeline); err != nil {
		return nil, fmt.Errorf("invalid pipeline: %w", err)
	}

	return bson.D{
		{Key: "aggregate", Value: req.Collection},
		{Key: "pipeline", Value: pipeline},
		{Key: "cursor", Value: bson.M{}},
	}, nil
}

func explainFind(req ExplainRequest) (bson.D, error) {
	filter, err := parseMap(req.Filter, bson.M{})
	if err != nil {
		return nil, fmt.Errorf("invalid filter: %w", err)
	}

	cmd := bson.D{{Key: "find", Value: req.Collection}, {Key: "filter", Value: filter}}

	for _, part := range []struct{ key, raw string }{{"sort", req.Sort}, {"projection", req.Projection}} {
		if part.raw == "" {
			continue
		}

		doc, err := parseMap(part.raw, nil)
		if err != nil {
			return nil, fmt.Errorf("invalid %s: %w", part.key, err)
		}
		cmd = append(cmd, bson.E{Key: part.key, Value: doc})
	}

	return cmd, nil
}
