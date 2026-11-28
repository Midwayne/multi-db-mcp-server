package server

// Compatibility tests: for every spec file shipped in the repository, they
// lock what an MCP client sees today — server identity and instructions,
// every tool's name, description and input schema, the resource list, and
// the list_connections / list_permissions results. New tools and new keys
// may appear; nothing recorded here may disappear or change.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"dbmcp/db"
	"dbmcp/internal/golden"
	"dbmcp/spec"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

var compatEnvRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)`)

func compatRepoRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}

	return filepath.Join(filepath.Dir(file), "..")
}

func compatSpecs(t *testing.T) []string {
	t.Helper()

	root := compatRepoRoot(t)
	recipes, err := filepath.Glob(filepath.Join(root, "examples", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return append([]string{filepath.Join(root, "spec.example.yaml")}, recipes...)
}

// loadCompatSpec loads a shipped spec with every ${VAR} it names unset, so
// defaults apply regardless of the developer's environment.
func loadCompatSpec(t *testing.T, path string) *spec.Spec {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, match := range compatEnvRef.FindAllStringSubmatch(string(raw), -1) {
		t.Setenv(match[1], "")
		os.Unsetenv(match[1])
	}

	cfg, err := spec.Load(path)
	if err != nil {
		t.Fatalf("Load %s: %v", path, err)
	}

	return cfg
}

// stubApp wires a loaded spec to stub adapters, so no database is needed.
func stubApp(t *testing.T, cfg *spec.Spec) *App {
	t.Helper()

	reg, err := db.NewRegistry(context.Background(), cfg, func(c spec.Connection) (db.Adapter, error) {
		return &stubAdapter{Meta: db.Meta{Conn: c}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return &App{Spec: cfg, Registry: reg}
}

func startCompatClient(t *testing.T, app *App) (*mcpclient.Client, *mcp.InitializeResult) {
	t.Helper()

	cl, err := mcpclient.NewInProcessClient(NewMCPServer(app))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })

	if err := cl.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	req := mcp.InitializeRequest{}
	req.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	req.Params.ClientInfo = mcp.Implementation{Name: "compat-test", Version: "1.0.0"}

	init, err := cl.Initialize(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	return cl, init
}

func TestExampleSpecsExposeSameMCPSurface(t *testing.T) {
	for _, path := range compatSpecs(t) {
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))

		t.Run(name, func(t *testing.T) {
			app := stubApp(t, loadCompatSpec(t, path))
			cl, init := startCompatClient(t, app)

			snapshot := map[string]any{
				"server":           init.ServerInfo,
				"instructions":     init.Instructions,
				"capabilities":     init.Capabilities,
				"tools":            compatTools(t, cl),
				"resources":        compatResources(t, cl),
				"list_connections": compatToolJSON(t, cl, ToolListConnections),
				"list_permissions": toolListsAsSets(compatToolJSON(t, cl, ToolListPermissions)),
			}

			golden.Check(t, filepath.Join("testdata", "compat", name+".json"), snapshot)
		})
	}
}

// compatTools keys tools by name, so a new tool is an added key, not a
// change to an array's length.
func compatTools(t *testing.T, cl *mcpclient.Client) map[string]mcp.Tool {
	t.Helper()

	listed, err := cl.ListTools(context.Background(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	out := make(map[string]mcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		out[tool.Name] = tool
	}

	return out
}

func compatResources(t *testing.T, cl *mcpclient.Client) map[string]mcp.Resource {
	t.Helper()

	listed, err := cl.ListResources(context.Background(), mcp.ListResourcesRequest{})
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}

	out := make(map[string]mcp.Resource, len(listed.Resources))
	for _, resource := range listed.Resources {
		out[resource.URI] = resource
	}

	return out
}

func compatToolJSON(t *testing.T, cl *mcpclient.Client, tool string) any {
	t.Helper()

	text := callToolText(t, cl, tool, nil)

	var out any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s JSON: %v\n%s", tool, err, text)
	}

	return out
}

// toolListsAsSets turns allowed_tools and denied_tools into {tool: true}
// objects. They list the whole tool catalog, so a new tool is an addition to
// the set, not a change to an existing entry.
func toolListsAsSets(reports any) any {
	list, _ := reports.([]any)
	for _, item := range list {
		report, ok := item.(map[string]any)
		if !ok {
			continue
		}

		for _, key := range []string{"allowed_tools", "denied_tools"} {
			names, _ := report[key].([]any)
			set := make(map[string]any, len(names))
			for _, name := range names {
				set[name.(string)] = true
			}
			report[key] = set
		}
	}

	return reports
}
