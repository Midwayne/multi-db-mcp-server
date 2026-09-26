package access

import "testing"

func TestSQLHiddenWrites(t *testing.T) {
	cases := []struct {
		sql  string
		want Operation
	}{
		{`WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d`, OpWrite},
		{`WITH a AS (SELECT 1), d AS (UPDATE t SET n=2 RETURNING *) SELECT * FROM d`, OpWrite},
		{`WITH a(n) AS MATERIALIZED (SELECT 1), b AS (SELECT 2) SELECT * FROM a`, OpRead},
		{`WITH RECURSIVE a AS (SELECT 1) SELECT * FROM a`, OpRead},
		{`EXPLAIN ANALYZE DELETE FROM t`, OpWrite},
		{`EXPLAIN (ANALYZE true, FORMAT JSON) WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d`, OpWrite},
		{`EXPLAIN (ANALYZE false) SELECT 1`, OpRead},
		{`SELECT * INTO backup FROM t`, OpAdmin},
		{`SELECT * FROM t FOR UPDATE`, OpWrite},
		{`SELECT $1`, OpRead},
		{`COPY t TO '/tmp/output'`, OpAdmin},
		{`COPY t FROM PROGRAM 'printf 1'`, OpAdmin},
		{`COPY (SELECT 1) TO STDOUT`, OpAdmin},
		{`SELECT 1 AS update`, OpRead},
		{`SELECT 1 AS into`, OpRead},
		{`SELECT update, insert, delete, merge FROM t`, OpRead},
		{`SELECT t.into FROM t`, OpRead},
		{`SELECT * FROM t FOR SHARE`, OpWrite},
		{`SELECT * FROM t FOR KEY SHARE`, OpWrite},
		{`SELECT * FROM t FOR NO KEY UPDATE`, OpWrite},
		{`SELECT 1 AS into INTO backup`, OpAdmin},
		{`SELECT $$a; DELETE FROM t; ' /* $$`, OpRead},
		{`SELECT $tag$a; DELETE FROM t; $tag$`, OpRead},
		{`/* outer /* nested */ comment */ SELECT 1`, OpRead},
		{`SELECT/* separate tokens */1; -- trailing`, OpRead},
		{`SELECT 'DELETE', "INTO" FROM t`, OpRead},
		{`SELECT E'it\'s; fine'`, OpRead},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			got, err := ClassifySQL(tc.sql)
			if err != nil || got != tc.want {
				t.Fatalf("got %s, %v; want %s", got, err, tc.want)
			}
		})
	}
	for _, sql := range []string{
		`SELECT $1; DELETE FROM t`, `SELECT $$ok$$; DELETE FROM t`,
		`SELECT $x$ok$x$; COMMIT; DELETE FROM t`, `SELECT E'it\'s'; DELETE FROM t`,
		`SELECT 1; /* nested /* x */ y */ DELETE FROM t`,
		`SELECT $x$unterminated`, `SELECT 'unterminated`, `/* unterminated`,
		`WITH x AS (SELECT 1`, `WITH x AS (SELECT 1)`, `SELECT 'ambiguous\'`,
	} {
		t.Run(sql, func(t *testing.T) {
			if _, err := ClassifySQL(sql); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestRedisSubcommandGuardrails(t *testing.T) {
	cases := []struct {
		cmd  string
		args []string
		want Operation
	}{
		{"SLOWLOG", []string{"RESET"}, OpAdmin},
		{"slowlog", []string{"get", "10"}, OpRead},
		{"SLOWLOG", []string{"LEN"}, OpRead},
		{"MEMORY", []string{"PURGE"}, OpAdmin},
		{"MEMORY", []string{"USAGE", "key"}, OpRead},
		{"MEMORY", []string{"future-subcommand"}, OpAdmin},
		{"MEMORY", nil, OpAdmin},
		{"XINFO", []string{"STREAM", "s"}, OpRead},
		{"XGROUP", []string{"CREATE", "s", "g", "$"}, OpWrite},
		{"GETEX", []string{"key"}, OpWrite},
		{"PFCOUNT", []string{"hll"}, OpWrite},
		{"TOUCH", []string{"key"}, OpWrite},
		{"COMMAND", nil, OpRead},
		{"EVAL", []string{`return redis.call('SET','k','v')`, "0"}, OpAdmin},
		{"FCALL", []string{"f", "0"}, OpAdmin},
		{"FT.UNKNOWN", nil, OpAdmin},
	}
	for _, tc := range cases {
		if got := ClassifyRedis(tc.cmd, tc.args...); got != tc.want {
			t.Errorf("%s %v: got %s, want %s", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestMongoPipelineGuardrails(t *testing.T) {
	for _, pipeline := range []string{
		`[{"$out":"backup"}]`, `[{"$merge":{"into":"backup"}}]`,
		`[{"\u0024out":"backup"}]`, `[{"$match":{},"$out":"backup"}]`,
		`[{"$facet":{"nested":[{"$out":"backup"}]}}]`,
		`[{"$lookup":{"from":"t","pipeline":[{"$merge":"backup"}],"as":"t"}}]`,
		`[{"$unionWith":{"coll":"t","pipeline":[{"$out":"backup"}]}}]`,
		`[{"$futureWrite":{}}]`, `null`, `{}`, `[{}]`,
	} {
		t.Run(pipeline, func(t *testing.T) {
			if err := ValidateMongoReadPipeline(pipeline); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
	for _, pipeline := range []string{
		`[]`, `[{"$match":{"x":1}},{"$group":{"_id":"$x","n":{"$sum":1}}}]`,
		`[{"$project":{"literal":{"$literal":{"$out":"just data"}}}}]`,
		`[{"$facet":{"nested":[{"$count":"n"}]}}]`,
		`[{"$lookup":{"from":"t","pipeline":[{"$limit":1}],"as":"t"}}]`,
		`[{"$unionWith":"t"}]`,
	} {
		t.Run(pipeline, func(t *testing.T) {
			if err := ValidateMongoReadPipeline(pipeline); err != nil {
				t.Fatal(err)
			}
		})
	}
}
