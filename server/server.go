package server

import (
	"fmt"

	"dbmcp/db"
	"dbmcp/spec"

	"github.com/mark3labs/mcp-go/server"
)

type App struct {
	Spec     *spec.Spec
	Registry *db.Registry

	// SpecDir is set when the spec came from a directory (-spec-dir); then
	// connection names carry a team prefix and FileErrors lists skipped files.
	SpecDir    string
	FileErrors []spec.FileError
}

// DirMode reports whether the spec was loaded from a spec directory.
func (a *App) DirMode() bool { return a.SpecDir != "" }

const dirModeInstructions = " Connections are grouped by team: each name is team.connection (for example teamA.orders), and list_connections shows each connection's team, description and status. A team whose spec file failed to load is missing; list_spec_errors says why."

func NewMCPServer(app *App) *server.MCPServer {
	instructions := fmt.Sprintf(
		"%s is a multi-database MCP server. Every spec connection is reachable by its name. Start with list_connections or list_permissions (omit connection for all databases, or pass connection for one). Then call engine tools with that connection name. Access modes (read_only, read_write, admin) are enforced per connection.",
		app.Spec.Server.Name,
	)
	if app.DirMode() {
		instructions += dirModeInstructions
	}
	s := server.NewMCPServer(
		app.Spec.Server.Name,
		app.Spec.Server.Version,
		server.WithInstructions(instructions),
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, true),
		server.WithRecovery(),
	)
	RegisterTools(s, app)
	RegisterResources(s, app)
	return s
}
