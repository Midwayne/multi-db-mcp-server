package postgres

import (
	"context"
	"fmt"

	"dbmcp/access"

	"github.com/jackc/pgx/v5"
)

// DatabaseInfo is a PostgreSQL database and the schemas it contains.
type DatabaseInfo struct {
	Name    string   `json:"name"`
	Schemas []string `json:"schemas"`
}

func (a *Adapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	names, err := a.databaseNames(ctx)
	if err != nil {
		return nil, err
	}
	current, err := a.currentDatabase(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(names))
	for _, name := range names {
		schemas, err := a.schemasInDatabase(ctx, name, current)
		if err != nil {
			schemas = []string{}
		}
		out = append(out, DatabaseInfo{Name: name, Schemas: schemas})
	}
	return out, nil
}

func (a *Adapter) ListSchemas(ctx context.Context) ([]map[string]any, error) {
	if a.pool == nil {
		return nil, fmt.Errorf("postgres pool is not connected")
	}
	names, err := schemaNames(ctx, a.pool)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		out = append(out, map[string]any{"name": name})
	}
	return out, nil
}

func (a *Adapter) databaseNames(ctx context.Context) ([]string, error) {
	if a.pool == nil {
		return nil, fmt.Errorf("postgres pool is not connected")
	}
	rows, err := a.pool.Query(ctx, `SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname`)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func (a *Adapter) currentDatabase(ctx context.Context) (string, error) {
	if a.pool == nil {
		return "", fmt.Errorf("postgres pool is not connected")
	}
	var name string
	err := a.pool.QueryRow(ctx, "SELECT current_database()").Scan(&name)
	return name, err
}

func (a *Adapter) schemasInDatabase(ctx context.Context, dbName, current string) ([]string, error) {
	if dbName == current {
		return schemaNames(ctx, a.pool)
	}
	if a.Conn.ConnectTimeoutDur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.Conn.ConnectTimeoutDur)
		defer cancel()
	}
	cfg, err := pgx.ParseConfig(a.Conn.URI)
	if err != nil {
		return nil, fmt.Errorf("postgres parse uri: %w", err)
	}
	cfg.Database = dbName
	if a.Access() == access.ModeReadOnly {
		cfg.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.ConnectTimeout = a.Conn.ConnectTimeoutDur
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	if err := a.checkRole(ctx, conn); err != nil {
		return nil, err
	}
	return schemaNames(ctx, conn)
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func schemaNames(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT schema_name
		FROM information_schema.schemata
		ORDER BY schema_name`)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func scanStrings(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (a *Adapter) ListTables(ctx context.Context, schema string) ([]map[string]any, error) {
	sqlText := `
		SELECT table_schema, table_name, table_type
		FROM information_schema.tables
		WHERE table_schema NOT IN ('pg_catalog', 'information_schema')`
	args := []any{}
	if schema != "" {
		sqlText += " AND table_schema = $1"
		args = append(args, schema)
	}
	sqlText += " ORDER BY table_schema, table_name"
	rows, err := a.pool.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result, err := collectRows(rows, a.MaxRows())
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}

func (a *Adapter) DescribeTable(ctx context.Context, schema, table string) ([]map[string]any, error) {
	if table == "" {
		return nil, fmt.Errorf("table is required")
	}
	if schema == "" {
		schema = "public"
	}
	rows, err := a.pool.Query(ctx, `
		SELECT column_name, data_type, is_nullable, column_default, ordinal_position
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2
		ORDER BY ordinal_position`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result, err := collectRows(rows, a.MaxRows())
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}

func (a *Adapter) Stats(ctx context.Context) (map[string]any, error) {
	row := a.pool.QueryRow(ctx, `
		SELECT
			current_database() AS database,
			current_user AS user,
			version() AS version,
			pg_size_pretty(pg_database_size(current_database())) AS size`)
	var database, user, version, size string
	if err := row.Scan(&database, &user, &version, &size); err != nil {
		return nil, err
	}
	return map[string]any{
		"database": database,
		"user":     user,
		"version":  version,
		"size":     size,
	}, nil
}

func (a *Adapter) Landscape(ctx context.Context) (any, error) {
	if err := a.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	tables, err := a.ListTables(ctx, "")
	if err != nil {
		return nil, err
	}
	grouped := map[string][]string{}
	for _, t := range tables {
		schema, _ := t["table_schema"].(string)
		name, _ := t["table_name"].(string)
		grouped[schema] = append(grouped[schema], name)
	}
	return grouped, nil
}

// ListIndexes lists the indexes on one table: name, method, key columns in
// order, uniqueness, partial predicate and the full definition. Expression
// keys have no column name; the definition shows them.
func (a *Adapter) ListIndexes(ctx context.Context, schema, table string) ([]map[string]any, error) {
	if table == "" {
		return nil, fmt.Errorf("table is required")
	}
	if schema == "" {
		schema = "public"
	}

	rows, err := a.pool.Query(ctx, `
		SELECT
			i.relname::text AS index_name,
			am.amname::text AS method,
			ARRAY(
				SELECT att.attname::text
				FROM unnest(ix.indkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_attribute att ON att.attrelid = t.oid AND att.attnum = k.attnum
				ORDER BY k.ord
			) AS columns,
			ix.indisunique AS is_unique,
			ix.indisprimary AS is_primary,
			pg_get_expr(ix.indpred, ix.indrelid) AS predicate,
			pg_get_indexdef(ix.indexrelid) AS definition
		FROM pg_index ix
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_am am ON am.oid = i.relam
		WHERE n.nspname = $1 AND t.relname = $2
		ORDER BY i.relname`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result, err := collectRows(rows, a.MaxRows())
	if err != nil {
		return nil, err
	}

	return result.Rows, nil
}
