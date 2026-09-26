package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"dbmcp/access"
	"dbmcp/db"
	"dbmcp/spec"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Adapter struct {
	db.Meta
	mu    sync.Mutex
	pool  *pgxpool.Pool
	ready bool
}

func New(conn spec.Connection) (*Adapter, error) {
	if conn.URI == "" {
		return nil, fmt.Errorf("postgres uri is required")
	}
	return &Adapter{Meta: db.Meta{Conn: conn}}, nil
}

func (a *Adapter) EnsureConnected(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ready && a.pool != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, a.Conn.ConnectTimeoutDur)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(a.Conn.URI)
	if err != nil {
		return fmt.Errorf("postgres parse uri: %w", err)
	}
	cfg.MaxConnIdleTime = a.Conn.InactivityTimeoutDur
	cfg.ConnConfig.ConnectTimeout = a.Conn.ConnectTimeoutDur
	if a.Access() == access.ModeReadOnly {
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.AfterConnect = a.checkRole
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("postgres connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("postgres ping: %w", err)
	}
	a.pool = pool
	a.ready = true
	return nil
}

func (a *Adapter) Ping(ctx context.Context) error {
	if err := a.EnsureConnected(ctx); err != nil {
		return err
	}
	return a.pool.Ping(ctx)
}

func (a *Adapter) Close(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pool != nil {
		a.pool.Close()
		a.pool = nil
	}
	a.ready = false
	return nil
}

func (a *Adapter) Connected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ready
}

func (a *Adapter) Identity(ctx context.Context) (any, error) {
	if err := a.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	row := a.pool.QueryRow(ctx, `
		SELECT
			current_user,
			session_user,
			current_database(),
			r.rolsuper,
			r.rolcreaterole,
			r.rolcreatedb,
			has_database_privilege(current_user, current_database(), 'CONNECT'),
			has_database_privilege(current_user, current_database(), 'CREATE'),
			has_database_privilege(current_user, current_database(), 'TEMP')
		FROM pg_roles r
		WHERE r.rolname = current_user`)
	var user, sessionUser, database string
	var superuser, createRole, createDB, canConnect, canCreate, canTemp bool
	if err := row.Scan(&user, &sessionUser, &database, &superuser, &createRole, &createDB, &canConnect, &canCreate, &canTemp); err != nil {
		return nil, err
	}
	return map[string]any{
		"user":         user,
		"session_user": sessionUser,
		"database":     database,
		"superuser":    superuser,
		"create_role":  createRole,
		"create_db":    createDB,
		"can_connect":  canConnect,
		"can_create":   canCreate,
		"can_temp":     canTemp,
	}, nil
}

func (a *Adapter) Query(ctx context.Context, sqlText, paramsJSON string) (*db.QueryResult, error) {
	op, err := access.ClassifySQL(sqlText)
	if err != nil {
		return nil, err
	}
	if !a.Access().Allows(op) {
		return nil, fmt.Errorf("%s", a.Access().DenyMessage(op))
	}
	if op != access.OpRead {
		return nil, fmt.Errorf("postgres_query only allows read statements; use postgres_execute for writes")
	}
	args, err := parseParams(paramsJSON)
	if err != nil {
		return nil, err
	}
	// Retain ownership of the physical connection through cleanup. Rolling a
	// transaction back does not release session advisory locks or every other
	// session resource created by a SELECT.
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if err := a.checkRole(ctx, conn.Conn()); err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := tx.Rollback(cleanup)
		if err == nil {
			// Keep pgx's prepared statement caches in sync with DISCARD ALL.
			err = conn.Conn().DeallocateAll(cleanup)
		}
		if err == nil {
			_, err = conn.Exec(cleanup, "DISCARD ALL")
		}
		if err != nil {
			// Never return a session with unknown state to the pool. pgxpool
			// removes closed connections when Release is called.
			_ = conn.Conn().Close(cleanup)
		}
	}()
	// Force the extended protocol: the server must accept exactly one statement,
	// even if the URI requests simple protocol or our classifier misses syntax.
	// Describe first so JSON objects/arrays use the server-inferred parameter types.
	args = append([]any{pgx.QueryExecModeDescribeExec}, args...)
	rows, err := tx.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRows(rows, a.MaxRows())
}

func (a *Adapter) Execute(ctx context.Context, sqlText, paramsJSON string) (*db.ExecResult, error) {
	op, err := access.ClassifySQL(sqlText)
	if err != nil {
		return nil, err
	}
	if op == access.OpRead {
		return nil, fmt.Errorf("postgres_execute is for writes; use postgres_query for SELECT")
	}
	if !a.Access().Allows(op) {
		return nil, fmt.Errorf("%s", a.Access().DenyMessage(op))
	}
	args, err := parseParams(paramsJSON)
	if err != nil {
		return nil, err
	}
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if err := a.checkRole(ctx, conn.Conn()); err != nil {
		return nil, err
	}
	args = append([]any{pgx.QueryExecModeDescribeExec}, args...)
	// pgx.Exec falls back to simple protocol for parameterless statements.
	// Query preserves our explicit protocol choice; Close drains any RETURNING
	// rows before reading the command tag and final server error.
	rows, err := conn.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &db.ExecResult{RowsAffected: rows.CommandTag().RowsAffected()}, nil
}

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

func (a *Adapter) queryMaps(ctx context.Context, sqlText string, args ...any) ([]map[string]any, error) {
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

func collectRows(rows pgx.Rows, max int) (*db.QueryResult, error) {
	fields := rows.FieldDescriptions()
	columns := make([]string, len(fields))
	for i, f := range fields {
		columns[i] = f.Name
	}
	var out []map[string]any
	truncated := false
	for rows.Next() {
		if max > 0 && len(out) >= max {
			truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, col := range columns {
			row[col] = jsonFriendly(vals[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &db.QueryResult{Columns: columns, Rows: out, RowCount: len(out), Truncated: truncated}, nil
}

func jsonFriendly(v any) any {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case time.Time:
		return t.Format(time.RFC3339Nano)
	default:
		return v
	}
}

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
