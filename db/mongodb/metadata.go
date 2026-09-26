package mongodb

import (
	"context"
	"fmt"
	"sort"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func (a *Adapter) Stats(ctx context.Context, dbName string) (bson.M, error) {
	resolved, err := a.ResolveDatabase(dbName)
	if err != nil {
		return nil, err
	}
	var stats bson.M
	err = a.client.Database(resolved).RunCommand(ctx, bson.D{{Key: "dbStats", Value: 1}}).Decode(&stats)
	return stats, err
}

// DatabaseInfo is a MongoDB database and the collections it contains.
type DatabaseInfo struct {
	Name        string   `json:"name"`
	Collections []string `json:"collections"`
}

func (a *Adapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	return a.listDatabasesWithCollections(ctx)
}

func (a *Adapter) ListCollections(ctx context.Context, dbName string) ([]string, error) {
	resolved, err := a.ResolveDatabase(dbName)
	if err != nil {
		return nil, err
	}
	return a.collectionNames(ctx, resolved)
}

func (a *Adapter) listDatabasesWithCollections(ctx context.Context) ([]DatabaseInfo, error) {
	if a.client == nil {
		return nil, fmt.Errorf("mongodb client is not connected")
	}
	dbNames, err := a.client.ListDatabaseNames(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	sort.Strings(dbNames)
	out := make([]DatabaseInfo, 0, len(dbNames))
	for _, name := range dbNames {
		cols, err := a.collectionNames(ctx, name)
		if err != nil {
			cols = []string{}
		}
		out = append(out, DatabaseInfo{Name: name, Collections: cols})
	}
	return out, nil
}

func (a *Adapter) collectionNames(ctx context.Context, dbName string) ([]string, error) {
	if a.client == nil {
		return nil, fmt.Errorf("mongodb client is not connected")
	}
	cols, err := a.client.Database(dbName).ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	if cols == nil {
		cols = []string{}
	}
	sort.Strings(cols)
	return cols, nil
}

func (a *Adapter) Landscape(ctx context.Context) (any, error) {
	if err := a.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	dbs, err := a.listDatabasesWithCollections(ctx)
	if err != nil {
		if a.Conn.Database == "" {
			return nil, err
		}
		cols, colErr := a.ListCollections(ctx, a.Conn.Database)
		if colErr != nil {
			cols = []string{}
		}
		dbs = []DatabaseInfo{{Name: a.Conn.Database, Collections: cols}}
	}
	hostData := make(map[string][]string, len(dbs))
	for _, info := range dbs {
		hostData[info.Name] = info.Collections
	}
	return hostData, nil
}
