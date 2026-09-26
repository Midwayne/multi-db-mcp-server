# Security and access boundaries

Every MCP client that can reach this server can choose any connection name in the spec. Access modes apply to connections, not to individual clients. Keep only trusted connections in one server instance. HTTP and SSE listen on `127.0.0.1`; use an authenticated proxy if remote clients need access. The server itself does not authenticate MCP callers.

## Database credentials

Use a distinct database credential for each access level. The MCP mode is a guard against mistakes, while database privileges limit the damage from unexpected database behavior.

- **PostgreSQL:** `read_only` and `read_write` connections refuse superuser credentials and membership in roles with server file/program access, role or database creation, replication, row-security bypass, backend signaling, checkpoint, subscription or maintenance privileges. This is checked on connect and before SQL requests. Grant the read role `CONNECT`, schema `USAGE`, and `SELECT` only on required tables. Grant the write role only the required `INSERT`, `UPDATE`, and `DELETE` privileges. Do not give either role object ownership, schema `CREATE`, or execution rights on elevated `SECURITY DEFINER` functions. Revoke unneeded `EXECUTE` grants on user functions and review triggers on writable tables. PostgreSQL read-only transactions block ordinary local writes, but a callable function or extension can have external effects. A permitted DML statement can invoke a trigger or privileged function that performs DDL. Database grants are the boundary for these cases.
- **MongoDB:** Use a MongoDB user with the built-in `read` role for `read_only` connections and limited write privileges for writable connections. `mongo_aggregate` allows reviewed read stages and rejects `$out`, `$merge`, and unknown stages in every mode. The `db_name` argument can select any database the supplied MongoDB credential can reach; restrict that credential to the intended databases.
- **Redis:** Use an ACL user restricted to required command categories and key patterns. The MCP command classifier checks the exact command and subcommand, but a configured `admin` connection can execute administrative commands. Redis logical databases share one server; `FLUSHALL` affects all of them.

## Penetration probes

Integration tests exercise direct writes, writable CTEs, `EXPLAIN ANALYZE`, multiple SQL statements, session setting changes, JSON parameters, PostgreSQL file export, session advisory locks, DML calling DDL functions, nested MongoDB output stages, JavaScript write attempts, Redis credential/ACL commands, scripting, subcommand mutations, and RESP-like command injection. The tests use isolated databases and verify stored values afterward.

A deliberately granted PostgreSQL `SECURITY DEFINER` function still created a table when called from permitted `read_write` DML. This confirms why roles and executable-function grants must be reviewed together. The mode filter cannot inspect the effects of arbitrary server-side code.
