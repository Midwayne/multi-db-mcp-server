package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbmcp/db"
	"dbmcp/spec"

	"github.com/mark3labs/mcp-go/mcp"
)

const (
	ordersSpec = `
tools:
  exclude: [postgres_execute]
connections:
  - name: orders
    type: postgres
    uri: postgres://u:p@localhost:5432/orders
    access: read_write
    description: Orders and refunds
`
	usersSpec = `
connections:
  - name: users
    type: mongodb
    uri: mongodb://localhost:27017
    database: app
  - name: archive
    type: postgres
    uri: postgres://u:p@localhost:5432/archive
    access: read_write
    connect_on_start: false
`
)

// dirApp loads a spec directory into stub adapters. Connections named in
// down fail to connect.
func dirApp(t *testing.T, down map[string]error) *App {
	t.Helper()

	dir := t.TempDir()
	for name, body := range map[string]string{
		"spec-orders.yml": ordersSpec,
		"spec-users.yml":  usersSpec,
		"spec-broken.yml": "connections: [",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	reg, err := db.NewRegistry(context.Background(), cfg.Spec, func(c spec.Connection) (db.Adapter, error) {
		return &stubAdapter{Meta: db.Meta{Conn: c}, connectErr: down[c.Name]}, nil
	})
	if err != nil {
		t.Fatalf("one unreachable team must not stop the server: %v", err)
	}

	return &App{Spec: cfg.Spec, Registry: reg, SpecDir: cfg.Dir, FileErrors: cfg.FileErrors}
}

func TestDirModeReportsTeamAndStatus(t *testing.T) {
	app := dirApp(t, map[string]error{"users.users": errors.New("connection refused")})
	cl, _ := startCompatClient(t, app)

	var listed []db.Info
	if err := json.Unmarshal([]byte(callToolText(t, cl, ToolListConnections, nil)), &listed); err != nil {
		t.Fatal(err)
	}

	byName := map[string]db.Info{}
	for _, info := range listed {
		byName[info.Name] = info
	}

	orders, users, archive := byName["orders.orders"], byName["users.users"], byName["users.archive"]
	if orders.Team != "orders" || orders.Description != "Orders and refunds" || orders.Status != db.StatusConnected {
		t.Fatalf("orders: %+v", orders)
	}
	if users.Status != db.StatusUnavailable || users.Error != "connection refused" {
		t.Fatalf("an unreachable connection should be unavailable with its error: %+v", users)
	}
	if archive.Status != db.StatusIdle || archive.Error != "" {
		t.Fatalf("connect_on_start: false should be idle: %+v", archive)
	}
}

func TestDirModeStatusRecoversOnReconnect(t *testing.T) {
	down := map[string]error{"users.users": errors.New("connection refused")}
	app := dirApp(t, down)

	adapter, err := app.Registry.Lookup("users.users")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := app.Registry.Get(context.Background(), "users.users"); err == nil {
		t.Fatal("expected the connection to still fail")
	}

	adapter.(*stubAdapter).connectErr = nil
	if _, err := app.Registry.Get(context.Background(), "users.users"); err != nil {
		t.Fatal(err)
	}

	if status, lastErr := app.Registry.State(adapter); status != db.StatusConnected || lastErr != "" {
		t.Fatalf("a successful reconnect should clear the error, got %s %q", status, lastErr)
	}
}

func TestDirModeListsSpecErrors(t *testing.T) {
	cl, init := startCompatClient(t, dirApp(t, nil))

	var skipped []spec.FileError
	if err := json.Unmarshal([]byte(callToolText(t, cl, ToolListSpecErrors, nil)), &skipped); err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0].File != "spec-broken.yml" || skipped[0].Team != "broken" {
		t.Fatalf("want the broken file reported, got %+v", skipped)
	}

	if !strings.Contains(init.Instructions, "team.connection") {
		t.Fatalf("directory mode instructions should explain team prefixes: %s", init.Instructions)
	}
}

func TestSingleFileModeHasNoSpecErrorsTool(t *testing.T) {
	app := newTestApp(t, mixedConnections(), spec.ToolsConfig{})
	cl, init := startCompatClient(t, app)

	tools, err := cl.ListTools(context.Background(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == ToolListSpecErrors {
			t.Fatal("list_spec_errors must exist only in directory mode")
		}
	}

	if strings.Contains(init.Instructions, "team.connection") {
		t.Fatal("single-file instructions must not mention team prefixes")
	}

	reports, err := app.permissionReports(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range reports {
		for _, name := range append(report.AllowedTools, report.DeniedTools...) {
			if name == ToolListSpecErrors {
				t.Fatalf("permission reports must not list directory-only tools: %+v", report)
			}
		}
	}
}

func TestDirModeFileToolsApplyPerTeam(t *testing.T) {
	app := dirApp(t, nil)

	reports, err := app.permissionReports(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}

	allowed := map[string][]string{}
	for _, report := range reports {
		allowed[report.Connection] = report.AllowedTools
	}

	if contains(allowed["orders.orders"], ToolPostgresExecute) {
		t.Fatal("the orders file excludes postgres_execute for its connections")
	}
	if !contains(allowed["users.archive"], ToolPostgresExecute) {
		t.Fatal("another team's read_write connection must keep postgres_execute")
	}
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}

	return false
}
