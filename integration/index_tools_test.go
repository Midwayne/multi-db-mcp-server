package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dbmcp/connect"
	"dbmcp/db"
	"dbmcp/server"
	"dbmcp/spec"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func seedPostgresIndexes(t *testing.T, port uint32) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, pgURI(port, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	for _, stmt := range []string{
		`DROP TABLE IF EXISTS indexed_orders`,
		`CREATE TABLE indexed_orders (id INT PRIMARY KEY, customer_id INT NOT NULL, placed_at DATE NOT NULL, status TEXT NOT NULL)`,
		`CREATE INDEX indexed_orders_customer_placed ON indexed_orders (customer_id, placed_at)`,
		`CREATE UNIQUE INDEX indexed_orders_open ON indexed_orders (customer_id) WHERE status = 'open'`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func TestPostgresListIndexes(t *testing.T) {
	pg := requirePostgres(t)
	seedPostgres(t, pg.Port)
	seedPostgresIndexes(t, pg.Port)

	app := newLiveApp(t, `
connections:
  - name: pg
    type: postgres
    uri: `+pgRestrictedURI(pg.Port, "app")+`
    access: read_only
`)
	cl := newMCPClient(t, app)

	var indexes []map[string]any
	decodeJSON(t, callToolText(t, cl, server.ToolPostgresListIndexes, map[string]any{"connection": "pg", "table": "indexed_orders"}), &indexes)

	byName := map[string]map[string]any{}
	for _, index := range indexes {
		byName[index["index_name"].(string)] = index
	}

	if len(byName) != 3 {
		t.Fatalf("want primary key + 2 indexes, got %v", indexes)
	}

	composite := byName["indexed_orders_customer_placed"]
	columns, _ := composite["columns"].([]any)
	if len(columns) != 2 || columns[0] != "customer_id" || columns[1] != "placed_at" || composite["method"] != "btree" {
		t.Fatalf("composite index columns must keep key order: %v", composite)
	}

	partial := byName["indexed_orders_open"]
	if partial["is_unique"] != true || !strings.Contains(partial["predicate"].(string), "open") {
		t.Fatalf("partial unique index: %v", partial)
	}
	if byName["indexed_orders_pkey"]["is_primary"] != true {
		t.Fatalf("primary key: %v", byName["indexed_orders_pkey"])
	}

	plan := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": "pg", "sql": "EXPLAIN SELECT * FROM items WHERE id = 1"})
	if !strings.Contains(plan, "QUERY PLAN") {
		t.Fatalf("EXPLAIN should work on a read_only connection: %s", plan)
	}
}

func seedMongoIndexes(t *testing.T, uri string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(ctx) }()

	coll := client.Database("inventory").Collection("indexed")
	_ = coll.Drop(ctx)
	if _, err := coll.InsertMany(ctx, []any{bson.M{"sku": "A-1", "color": "red"}, bson.M{"sku": "B-2", "color": "blue"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "sku", Value: 1}}}); err != nil {
		t.Fatal(err)
	}
}

func TestMongoExplain(t *testing.T) {
	mongoServer := requireMongo(t)
	seedMongoIndexes(t, mongoServer.URI())

	app := newLiveApp(t, `
connections:
  - name: mongo
    type: mongodb
    uri: `+mongoServer.URI()+`
    database: inventory
    access: read_only
`)
	cl := newMCPClient(t, app)
	args := func(extra map[string]any) map[string]any {
		out := map[string]any{"connection": "mongo", "collection_name": "indexed"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	indexed := callToolText(t, cl, server.ToolMongoExplain, args(map[string]any{"filter": `{"sku": "A-1"}`}))
	if !strings.Contains(indexed, "IXSCAN") {
		t.Fatalf("a filter on an indexed field should plan an IXSCAN: %s", indexed)
	}

	scan := callToolText(t, cl, server.ToolMongoExplain, args(map[string]any{"filter": `{"color": "red"}`}))
	if !strings.Contains(scan, "COLLSCAN") {
		t.Fatalf("a filter on an unindexed field should plan a COLLSCAN: %s", scan)
	}

	pipeline := callToolText(t, cl, server.ToolMongoExplain, args(map[string]any{"pipeline": `[{"$match": {"sku": "A-1"}}]`}))
	if !strings.Contains(pipeline, "IXSCAN") {
		t.Fatalf("an aggregation should be explained too: %s", pipeline)
	}

	if msg := callToolError(t, cl, server.ToolMongoExplain, args(map[string]any{"pipeline": `[{"$out": "copy"}]`})); !strings.Contains(msg, "$out") {
		t.Fatalf("write stages must be refused: %s", msg)
	}
	if msg := callToolError(t, cl, server.ToolMongoExplain, args(map[string]any{"filter": `{}`, "pipeline": `[]`})); !strings.Contains(msg, "either") {
		t.Fatalf("filter and pipeline together must be refused: %s", msg)
	}
}

func TestSpecDirLiveTeams(t *testing.T) {
	pg := requirePostgres(t)
	mongoServer := requireMongo(t)
	seedPostgres(t, pg.Port)

	dir := t.TempDir()
	files := map[string]string{
		"spec-orders.yml":  "connections:\n  - name: db\n    type: postgres\n    uri: " + pgRestrictedURI(pg.Port, "app") + "\n",
		"spec-catalog.yml": "connections:\n  - name: db\n    type: mongodb\n    uri: " + mongoServer.URI() + "\n    database: inventory\n",
		"spec-down.yml":    "defaults:\n  connect_timeout: 1s\nconnections:\n  - name: db\n    type: postgres\n    uri: postgres://u:p@127.0.0.1:1/none?sslmode=disable\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := spec.LoadConfig("", dir)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := connect.NewRegistry(context.Background(), cfg.Spec)
	if err != nil {
		t.Fatalf("an unreachable team must not stop the server: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close(context.Background()) })

	cl := newMCPClient(t, &server.App{Spec: cfg.Spec, Registry: reg, SpecDir: cfg.Dir})

	var listed []db.Info
	decodeJSON(t, callToolText(t, cl, server.ToolListConnections, nil), &listed)

	status := map[string]db.Status{}
	for _, info := range listed {
		status[info.Name] = info.Status
	}
	if status["orders.db"] != db.StatusConnected || status["catalog.db"] != db.StatusConnected || status["down.db"] != db.StatusUnavailable {
		t.Fatalf("unexpected team status: %v", status)
	}

	items := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": "orders.db", "sql": "SELECT name FROM items WHERE id = 1"})
	if !strings.Contains(items, "widget") {
		t.Fatalf("query through a team-prefixed connection: %s", items)
	}
}
