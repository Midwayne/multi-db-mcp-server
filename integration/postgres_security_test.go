package integration

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbmcp/db/postgres"
	"dbmcp/spec"
	"github.com/jackc/pgx/v5"
)

func securityPGAdapter(t *testing.T, uri, mode string) *postgres.Adapter {
	t.Helper()
	cfg := spec.Spec{Connections: []spec.Connection{{Name: "probe", Type: "postgres", URI: uri, Access: mode}}}
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	a, err := postgres.New(cfg.Connections[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func TestPostgresRejectsElevatedCredentials(t *testing.T) {
	pg := requirePostgres(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, pgURI(pg.Port, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, q := range []string{
		`CREATE ROLE security_probe LOGIN NOINHERIT PASSWORD 'probe'`,
		`CREATE ROLE security_bridge NOLOGIN`,
	} {
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer owner.Exec(ctx, `DROP ROLE security_probe; DROP ROLE security_bridge`)
	probeURI := fmt.Sprintf("postgres://security_probe:probe@127.0.0.1:%d/app?sslmode=disable&pool_max_conns=1", pg.Port)
	deny := func(t *testing.T, uri, mode string) {
		t.Helper()
		a := securityPGAdapter(t, uri, mode)
		err := a.EnsureConnected(ctx)
		if err == nil || !strings.Contains(err.Error(), "refuses elevated") {
			t.Fatalf("expected credential rejection: %v", err)
		}
		if a.Connected() {
			t.Fatal("rejected connection marked ready")
		}
		if strings.Contains(uri, "postgres:postgres@") && !strings.Contains(err.Error(), `role "postgres"`) {
			t.Fatalf("error should identify the authenticated login: %v", err)
		}
	}
	for _, mode := range []string{"read_only", "read_write"} {
		t.Run(mode+"/superuser", func(t *testing.T) { deny(t, pgURI(pg.Port, "app"), mode) })
		t.Run(mode+"/masked_session_user", func(t *testing.T) {
			deny(t, pgURI(pg.Port, "app")+"&options="+strings.ReplaceAll(url.QueryEscape("-c role=dbmcp_app"), "+", "%20"), mode)
		})
	}
	for _, flag := range []string{"SUPERUSER", "CREATEROLE", "CREATEDB", "REPLICATION", "BYPASSRLS"} {
		t.Run(flag, func(t *testing.T) {
			if _, err := owner.Exec(ctx, "ALTER ROLE security_probe "+flag); err != nil {
				t.Fatal(err)
			}
			defer owner.Exec(ctx, "ALTER ROLE security_probe NO"+flag)
			deny(t, probeURI, "read_only")
			deny(t, probeURI, "read_write")
		})
	}
	for _, role := range []string{"pg_read_server_files", "pg_write_server_files", "pg_execute_server_program", "pg_signal_backend"} {
		t.Run(role, func(t *testing.T) {
			if _, err := owner.Exec(ctx, "GRANT "+role+" TO security_bridge"); err != nil {
				t.Fatal(err)
			}
			defer owner.Exec(ctx, "REVOKE "+role+" FROM security_bridge")
			if _, err := owner.Exec(ctx, "GRANT security_bridge TO security_probe"); err != nil {
				t.Fatal(err)
			}
			defer owner.Exec(ctx, "REVOKE security_bridge FROM security_probe")
			deny(t, probeURI, "read_only")
			deny(t, probeURI, "read_write")
		})
	}
	// Rechecking requests must detect grants made after a pooled connection opened.
	a := securityPGAdapter(t, probeURI, "read_write")
	if err := a.EnsureConnected(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Query(ctx, "SELECT 1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, "GRANT pg_write_server_files TO security_probe"); err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, err := a.Query(ctx, "SELECT 1", ""); return err },
		func() error { _, err := a.Execute(ctx, "DELETE FROM nonexistent", ""); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "refuses elevated") {
			t.Fatalf("later grant bypassed guard: %v", err)
		}
	}
	if _, err := owner.Exec(ctx, "REVOKE pg_write_server_files FROM security_probe"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Query(ctx, "SELECT 1", ""); err != nil {
		t.Fatal(err)
	}
	// Explicit admin connections retain their intended capabilities.
	admin := securityPGAdapter(t, pgURI(pg.Port, "app"), "admin")
	if err := admin.EnsureConnected(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresDatabaseCodeRequiresRestrictedGrants(t *testing.T) {
	pg := requirePostgres(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, pgURI(pg.Port, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, q := range []string{
		`CREATE TABLE security_records (value integer)`,
		`CREATE FUNCTION security_ddl() RETURNS integer LANGUAGE plpgsql AS $$ BEGIN CREATE TABLE security_escalated (id integer); RETURN 1; END $$`,
		`CREATE FUNCTION security_definer() RETURNS integer LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public AS $$ BEGIN CREATE TABLE public.security_escalated (id integer); RETURN 1; END $$`,
		`REVOKE EXECUTE ON FUNCTION security_definer() FROM PUBLIC`,
		`SELECT lo_from_bytea(910001, convert_to('export probe','UTF8'))`,
	} {
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer owner.Exec(ctx, `DROP TABLE IF EXISTS security_escalated; DROP TABLE security_records; DROP FUNCTION security_ddl(); DROP FUNCTION security_definer(); SELECT lo_unlink(910001)`)
	a := securityPGAdapter(t, pgRestrictedURI(pg.Port, "app"), "read_write")
	if err := a.EnsureConnected(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`INSERT INTO security_records VALUES (security_ddl())`, `INSERT INTO security_records VALUES (security_definer())`} {
		if _, err := a.Execute(ctx, q, ""); err == nil {
			t.Fatalf("database grants allowed hidden DDL: %s", q)
		}
	}
	marker := filepath.Join(t.TempDir(), "export.txt")
	if _, err := a.Query(ctx, `SELECT lo_export(910001,$1)`, fmt.Sprintf("[%q]", marker)); err == nil {
		t.Fatal("database grants allowed file export")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("export marker exists or cannot be checked: %v", err)
	}
	var table *string
	if err := owner.QueryRow(ctx, `SELECT to_regclass('security_escalated')::text`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	if table != nil {
		t.Fatal("hidden DDL created a table")
	}
	// Demonstrate the trust boundary: granting an elevated SECURITY DEFINER
	// function reintroduces DDL despite a restricted login. Revoke it afterward.
	if _, err := owner.Exec(ctx, `GRANT EXECUTE ON FUNCTION security_definer() TO dbmcp_app`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Execute(ctx, `INSERT INTO security_records VALUES (security_definer())`, ""); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx, `SELECT to_regclass('security_escalated')::text`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	if table == nil {
		t.Fatal("expected elevated function fixture to demonstrate the database-code boundary")
	}
	t.Log("Confirmed: granting a SECURITY DEFINER function can bypass the read_write DDL policy; database EXECUTE grants remain a required boundary")
}
