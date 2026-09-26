package postgres

import (
	"context"
	"fmt"

	"dbmcp/access"
	"github.com/jackc/pgx/v5"
)

// checkRole rejects credentials that can escape SQL access filtering through
// server-level privileges. Check session_user and reachable roles, not just
// current_user: SET ROLE in a connection URI must not hide an elevated login.
// This is not a sandbox for user-defined functions, operators, or triggers.
func (a *Adapter) checkRole(ctx context.Context, conn *pgx.Conn) error {
	if a.Access() == access.ModeAdmin {
		return nil
	}
	if !a.Access().Allows(access.OpRead) {
		return fmt.Errorf("%s", a.Access().DenyMessage(access.OpRead))
	}
	var role string
	err := conn.QueryRow(ctx, `
  SELECT r.rolname
  FROM pg_catalog.pg_roles AS r
  WHERE (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb
         OR r.rolreplication OR r.rolbypassrls
         OR r.rolname IN ('pg_read_server_files', 'pg_write_server_files',
            'pg_execute_server_program', 'pg_signal_backend', 'pg_checkpoint',
            'pg_create_subscription', 'pg_maintain'))
    AND (r.rolname = session_user OR r.rolname = $1::name
         OR pg_catalog.pg_has_role(session_user, r.oid, 'MEMBER')
         OR pg_catalog.pg_has_role($1::name, r.oid, 'MEMBER'))
  ORDER BY CASE WHEN r.rolname = $1::name THEN 0
                WHEN r.rolname = session_user THEN 1 ELSE 2 END, r.rolname
  LIMIT 1`, pgx.QueryExecModeDescribeExec, conn.Config().User).Scan(&role)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("verify postgres role privileges: %w", err)
	}
	return fmt.Errorf("connection access mode %q refuses elevated PostgreSQL role %q; use restricted database credentials (admin mode is only for intentional administration)", a.Access(), role)
}
