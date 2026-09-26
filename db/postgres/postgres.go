package postgres

import (
	"context"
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
