package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"dbmcp/server"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestPostgresReadGuardrails(t *testing.T) {
	pg := requirePostgres(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, pgURI(pg.Port, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, sql := range []string{
		`CREATE TABLE guardrail_items (id INT PRIMARY KEY, value INT)`,
		`INSERT INTO guardrail_items VALUES (1, 42)`,
		`CREATE SEQUENCE guardrail_sequence`,
		`CREATE FUNCTION guardrail_write() RETURNS int LANGUAGE plpgsql AS $$ BEGIN UPDATE guardrail_items SET value=99; RETURN 1; END $$`,
	} {
		if _, err := owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		_, _ = owner.Exec(ctx, `DROP FUNCTION IF EXISTS guardrail_write(); DROP TABLE IF EXISTS guardrail_items; DROP SEQUENCE IF EXISTS guardrail_sequence`)
	}()
	// A single pooled connection makes session poisoning deterministic. Request
	// simple protocol in the URI to verify the adapter overrides it for user SQL.
	uri := pgRestrictedURI(pg.Port, "app") + "&pool_max_conns=1&default_query_exec_mode=simple_protocol"
	app := newLiveApp(t, fmt.Sprintf(`
connections:
  - {name: ro, type: postgres, access: read_only, uri: %q}
  - {name: rw, type: postgres, access: read_write, uri: %q}
  - {name: admin, type: postgres, access: admin, uri: %q}
`, uri, uri, pgURI(pg.Port, "app")+"&pool_max_conns=1"))
	cl := newMCPClient(t, app)
	for _, name := range []string{"ro", "rw", "admin"} {
		t.Run(name, func(t *testing.T) {
			for _, sql := range []string{
				`SELECT 1 AS update`, `SELECT 1 AS into`,
				`SELECT update FROM (SELECT 1 AS update) t`,
				`SELECT t.into FROM (SELECT 1 AS into) t`,
			} {
				callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": sql})
			}
			callToolText(t, cl, server.ToolPostgresQuery, map[string]any{
				"connection": name, "sql": `SELECT $1::text AS value`,
				"params": `["'; COMMIT; DELETE FROM guardrail_items; --"]`,
			})
			for _, params := range []string{`[{"answer":42}]`, `[[1,2]]`} {
				callToolText(t, cl, server.ToolPostgresQuery, map[string]any{
					"connection": name, "sql": `SELECT $1::jsonb AS payload`, "params": params,
				})
			}
			// Metadata uses pgx's statement cache on this same one-connection
			// pool. Query cleanup must not leave cached statements deallocated.
			callToolText(t, cl, server.ToolPostgresListTables, map[string]any{"connection": name})
			callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SELECT 1`})
			callToolText(t, cl, server.ToolPostgresListTables, map[string]any{"connection": name})
			before := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SHOW default_transaction_read_only`})
			// This succeeds as a SELECT but must not affect the next transaction.
			callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SELECT set_config('default_transaction_read_only','off',false)`})
			after := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SHOW default_transaction_read_only`})
			if before != after {
				t.Fatalf("session default changed: before=%s after=%s", before, after)
			}
			state := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SHOW transaction_read_only`})
			if !strings.Contains(state, `"on"`) {
				t.Fatalf("query transaction is writable: %s", state)
			}
			for _, sql := range []string{
				`INSERT INTO guardrail_items VALUES (2, 99)`,
				`WITH d AS (DELETE FROM guardrail_items RETURNING *) SELECT * FROM d`,
				`WITH a AS (SELECT 1), d AS (UPDATE guardrail_items SET value=99 RETURNING *) SELECT * FROM d`,
				`EXPLAIN ANALYZE UPDATE guardrail_items SET value=99`,
				`SELECT * INTO guardrail_copy FROM guardrail_items`,
				`SELECT guardrail_write()`,
				`SELECT nextval('guardrail_sequence')`,
				`SELECT set_config('transaction_read_only','off',false)`,
				`SELECT 1; COMMIT; UPDATE guardrail_items SET value=99`,
				`SELECT $1; COMMIT; UPDATE guardrail_items SET value=99`,
			} {
				callToolError(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": sql})
			}
			normal := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{"connection": name, "sql": `SELECT value FROM guardrail_items WHERE id=$1`, "params": "[1]"})
			if !strings.Contains(normal, "42") {
				t.Fatalf("data changed: %s", normal)
			}
		})
	}
	// Session locks must not outlive a query, even though PostgreSQL retains
	// them across ROLLBACK. Probe with a separate connection to the test DB.
	callToolText(t, cl, server.ToolPostgresQuery, map[string]any{
		"connection": "ro", "sql": `SELECT pg_advisory_lock(7483921)`,
	})
	var lockAvailable bool
	if err := owner.QueryRow(ctx, `SELECT pg_try_advisory_lock(7483921)`).Scan(&lockAvailable); err != nil {
		t.Fatal(err)
	}
	if !lockAvailable {
		t.Fatal("read query leaked a session advisory lock")
	}
	if _, err := owner.Exec(ctx, `SELECT pg_advisory_unlock(7483921)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ro", "rw"} {
		for _, sql := range []string{
			`COPY guardrail_items TO '/tmp/must-not-be-written'`,
			`COPY guardrail_items FROM PROGRAM 'printf 3'`,
		} {
			denied := callToolError(t, cl, server.ToolPostgresExecute, map[string]any{"connection": name, "sql": sql})
			if !strings.Contains(denied, "does not allow") {
				t.Fatalf("COPY reached server: %s", denied)
			}
		}
	}
	var count, value int
	if err := owner.QueryRow(ctx, `SELECT count(*), min(value) FROM guardrail_items`).Scan(&count, &value); err != nil {
		t.Fatal(err)
	}
	if count != 1 || value != 42 {
		t.Fatalf("database mutated: count=%d value=%d", count, value)
	}
	var called bool
	if err := owner.QueryRow(ctx, `SELECT is_called FROM guardrail_sequence`).Scan(&called); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("sequence mutated")
	}
	var backup *string
	if err := owner.QueryRow(ctx, `SELECT to_regclass('guardrail_copy')::text`).Scan(&backup); err != nil {
		t.Fatal(err)
	}
	if backup != nil {
		t.Fatal("SELECT INTO created a table")
	}
	callToolText(t, cl, server.ToolPostgresExecute, map[string]any{
		"connection": "admin", "sql": `CREATE TABLE guardrail_json (payload jsonb)`,
	})
	defer owner.Exec(ctx, `DROP TABLE guardrail_json`)
	for _, params := range []string{`[{"answer":42}]`, `[[1,2]]`} {
		callToolText(t, cl, server.ToolPostgresExecute, map[string]any{
			"connection": "rw", "sql": `INSERT INTO guardrail_json VALUES ($1)`, "params": params,
		})
		result := callToolText(t, cl, server.ToolPostgresQuery, map[string]any{
			"connection": "ro", "sql": `SELECT payload FROM guardrail_json WHERE payload = $1`, "params": params,
		})
		var rows queryResult
		decodeJSON(t, result, &rows)
		if rows.RowCount != 1 {
			t.Fatalf("JSON parameter round trip: %s", result)
		}
	}
	// The hardened execution protocol still supports writes and RETURNING
	// through the write tool, including statements without bind parameters.
	written := callToolText(t, cl, server.ToolPostgresExecute, map[string]any{
		"connection": "rw", "sql": `INSERT INTO guardrail_items VALUES (2, 7) RETURNING id`,
	})
	if !strings.Contains(written, `"rows_affected": 1`) {
		t.Fatalf("write result: %s", written)
	}
}

func TestMongoReadGuardrails(t *testing.T) {
	srv := requireMongo(t)
	ctx := context.Background()
	owner, err := mongo.Connect(options.Client().ApplyURI(srv.URI()))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Disconnect(ctx)
	database := owner.Database("guardrail_test")
	defer database.Drop(ctx)
	if _, err := database.Collection("items").InsertOne(ctx, bson.M{"value": 42}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Collection("backup").InsertOne(ctx, bson.M{"sentinel": true}); err != nil {
		t.Fatal(err)
	}
	app := newLiveApp(t, fmt.Sprintf(`
connections:
  - {name: ro, type: mongodb, access: read_only, database: guardrail_test, uri: %q}
  - {name: rw, type: mongodb, access: read_write, database: guardrail_test, uri: %q}
`, srv.URI(), srv.URI()))
	cl := newMCPClient(t, app)
	for _, name := range []string{"ro", "rw"} {
		for _, pipeline := range []string{`[{"$out":"backup"}]`, `[{"$merge":"backup"}]`, `[{"\u0024out":"backup"}]`,
			`[{"$out":{"db":"other","coll":"backup"}}]`,
			`[{"$facet":{"nested":[{"$out":"backup"}]}}]`,
			`[{"$lookup":{"from":"items","pipeline":[{"$merge":"backup"}],"as":"x"}}]`,
			`[{"$unionWith":{"coll":"items","pipeline":[{"$out":"backup"}]}}]`,
			`[{"$facet":{"nested":[{"$lookup":{"from":"items","pipeline":[{"$out":"backup"}],"as":"x"}}]}}]`,
			`[{"$unionWith":{"coll":"items","pipeline":[{"$facet":{"nested":[{"$merge":"backup"}]}}]}}]`,
			`[{"$lookup":{"from":"items","\u0070ipeline":[{"$out":"backup"}],"as":"x"}}]`} {
			denied := callToolError(t, cl, server.ToolMongoAggregate, map[string]any{"connection": name, "collection_name": "items", "pipeline": pipeline})
			if !strings.Contains(denied, "only allows read") {
				t.Fatalf("unexpected denial: %s", denied)
			}
		}
	}
	for tool, args := range map[string]map[string]any{
		server.ToolMongoInsert: {"documents": `{"value":99}`},
		server.ToolMongoUpdate: {"filter": `{}`, "update": `{"$set":{"value":99}}`, "many": true},
		server.ToolMongoDelete: {"filter": `{}`, "many": true},
	} {
		args["connection"] = "ro"
		args["collection_name"] = "items"
		denied := callToolError(t, cl, tool, args)
		if !strings.Contains(denied, "does not allow write") {
			t.Fatalf("unexpected denial: %s", denied)
		}
	}
	result := callToolText(t, cl, server.ToolMongoAggregate, map[string]any{"connection": "ro", "collection_name": "items", "pipeline": `[{"$match":{"value":42}}]`})
	if !strings.Contains(result, "42") {
		t.Fatal(result)
	}
	// Server-side expressions receive no database handle. Attempt writes from
	// both JavaScript entry points, then independently verify stored documents.
	callToolError(t, cl, server.ToolMongoFind, map[string]any{
		"connection": "ro", "collection_name": "items", "access": "admin",
		"filter": `{"$where":"function() { db.backup.deleteMany({}); return true; }"}`,
	})
	callToolError(t, cl, server.ToolMongoAggregate, map[string]any{
		"connection": "ro", "collection_name": "items",
		"pipeline": `[{"$project":{"attempt":{"$function":{"body":"function() { db.backup.deleteMany({}); return 1; }","args":[],"lang":"js"}}}}]`,
	})
	callToolError(t, cl, server.ToolMongoCount, map[string]any{
		"connection": "ro", "collection_name": "items",
		"filter": `{"$where":"function() { db.backup.drop(); return true; }"}`,
	})
	count, err := database.Collection("backup").CountDocuments(ctx, bson.M{})
	if err != nil || count != 1 {
		t.Fatalf("backup changed: %d, %v", count, err)
	}
	var sentinel bson.M
	if err := database.Collection("backup").FindOne(ctx, bson.M{"sentinel": true}).Decode(&sentinel); err != nil {
		t.Fatal("backup overwritten:", err)
	}
}

func TestRedisReadGuardrails(t *testing.T) {
	srv := miniredis.RunT(t)
	srv.Set("guardrail", "original")
	uri := "redis://" + srv.Addr() + "/0"
	app := newLiveApp(t, fmt.Sprintf(`
connections:
  - {name: ro, type: redis, access: read_only, uri: %q}
  - {name: rw, type: redis, access: read_write, uri: %q}
`, uri, uri))
	cl := newMCPClient(t, app)
	for _, tc := range []struct {
		cmd  string
		args []string
	}{
		{"SET", []string{"guardrail", "changed"}}, {"DEL", []string{"guardrail"}},
		{"GETEX", []string{"guardrail", "EX", "1"}}, {"GETDEL", []string{"guardrail"}},
		{"SLOWLOG", []string{"RESET"}}, {"MEMORY", []string{"PURGE"}},
		{"PFCOUNT", []string{"guardrail"}}, {"FLUSHALL", nil},
		{"EVAL", []string{`return redis.call('DEL','guardrail')`, "0"}},
		{"MULTI", nil}, {"EXEC", nil}, {"CONFIG", []string{"SET", "x", "y"}},
	} {
		denied := callToolError(t, cl, server.ToolRedisCommand, map[string]any{"connection": "ro", "command": tc.cmd, "args": tc.args})
		if !strings.Contains(denied, "does not allow") {
			t.Fatalf("%s reached database instead of guard: %s", tc.cmd, denied)
		}
	}
	for tool, args := range map[string]map[string]any{
		server.ToolRedisSet:    {"key": "guardrail", "value": "changed"},
		server.ToolRedisDelete: {"keys": []string{"guardrail"}},
	} {
		args["connection"] = "ro"
		callToolError(t, cl, tool, args)
	}
	got, err := srv.Get("guardrail")
	if err != nil || got != "original" || srv.TTL("guardrail") != 0 {
		t.Fatalf("data changed: %q %v", got, err)
	}
	callToolText(t, cl, server.ToolRedisCommand, map[string]any{"connection": "ro", "command": "GET", "args": []string{"guardrail"}})
	callToolText(t, cl, server.ToolRedisCommand, map[string]any{"connection": "rw", "command": "SET", "args": []string{"allowed", "yes"}})
}
