package spec_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbmcp/spec"

	_ "dbmcp/connect"
)

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const teamASpec = `
defaults:
  max_rows: 500
tools:
  exclude: [redis_command]
connections:
  - name: cache
    type: redis
    uri: redis://localhost:6379/0
    description: Session cache
`

const teamBSpec = `
team: billing
connections:
  - name: cache
    type: redis
    uri: redis://localhost:6379/1
    fail_on_connect_error: true
  - name: queue
    type: redis
    uri: redis://localhost:6379/2
`

func connectionsByName(cfg *spec.Config) map[string]spec.Connection {
	out := map[string]spec.Connection{}
	for _, c := range cfg.Spec.Connections {
		out[c.Name] = c
	}

	return out
}

func TestLoadDirScopesEachTeam(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "spec-teamA.yml", teamASpec)
	writeFile(t, dir, "billing.yaml", teamBSpec)
	writeFile(t, dir, "notes.md", "not a spec")

	cfg, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}

	conns := connectionsByName(cfg)
	if len(conns) != 3 || len(cfg.FileErrors) != 0 {
		t.Fatalf("want 3 connections and no errors, got %v / %v", conns, cfg.FileErrors)
	}

	a, b := conns["teamA.cache"], conns["billing.cache"]
	if a.Team != "teamA" || b.Team != "billing" || conns["billing.queue"].Team != "billing" {
		t.Fatalf("team from file name or team field not applied: %+v", conns)
	}
	if a.Description != "Session cache" {
		t.Fatalf("description not kept: %q", a.Description)
	}
	if a.MaxRowsVal != 500 || b.MaxRowsVal != spec.DefaultMaxRows {
		t.Fatalf("each file must use its own defaults, got teamA=%d billing=%d", a.MaxRowsVal, b.MaxRowsVal)
	}
	if a.ToolAllowed("redis_command") || !b.ToolAllowed("redis_command") {
		t.Fatal("a file's tools list must apply to its own connections only")
	}
}

func TestLoadDirDoesNotFailOnConnectByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "spec-teamA.yml", teamASpec)
	writeFile(t, dir, "billing.yaml", teamBSpec)

	cfg, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	conns := connectionsByName(cfg)
	if conns["teamA.cache"].FailOnConnectErrorVal {
		t.Fatal("directory mode should not fail on connect errors unless a file asks to")
	}
	if !conns["billing.cache"].FailOnConnectErrorVal {
		t.Fatal("an explicit fail_on_connect_error: true must be kept")
	}
}

func TestLoadDirSkipsBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "spec-teamA.yml", teamASpec)
	writeFile(t, dir, "spec-bad.yml", "connections: [oops")
	writeFile(t, dir, "spec-unknown.yml", "connections:\n  - name: x\n    type: oracle\n")
	writeFile(t, dir, "spec-zz.yml", "team: teamA\n"+strings.TrimPrefix(teamBSpec, "\nteam: billing\n"))
	writeFile(t, dir, "spec-bad name.yml", teamASpec)

	cfg, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatalf("one good team should still load: %v", err)
	}

	if len(cfg.Spec.Connections) != 1 || cfg.Spec.Connections[0].Name != "teamA.cache" {
		t.Fatalf("only teamA should load, got %+v", cfg.Spec.Connections)
	}

	skipped := map[string]string{}
	for _, fe := range cfg.FileErrors {
		skipped[fe.File] = fe.Error
	}
	if len(skipped) != 4 {
		t.Fatalf("want 4 skipped files, got %v", skipped)
	}
	if !strings.Contains(skipped["spec-zz.yml"], "already defined by spec-teamA.yml") {
		t.Fatalf("duplicate team not reported: %v", skipped)
	}
	if !strings.Contains(skipped["spec-bad name.yml"], "letters, digits") {
		t.Fatalf("invalid team name not reported: %v", skipped)
	}
}

func TestLoadDirFailsWhenNoTeamLoads(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "spec-bad.yml", "connections: [oops")

	_, err := spec.LoadDir(dir)
	if err == nil || !strings.Contains(err.Error(), "spec-bad.yml") {
		t.Fatalf("expected an error naming the broken file, got %v", err)
	}

	_, err = spec.LoadDir(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no .yaml") {
		t.Fatalf("expected an empty-directory error, got %v", err)
	}
}

func TestLoadDirServerSettings(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "server.yml", "server:\n  name: Team DBs\n  serve_mode: http\n  port: 9090\n")
	writeFile(t, dir, "spec-teamA.yml", "server:\n  port: 1234\n"+teamASpec)

	cfg, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	server := cfg.Spec.Server
	if server.Name != "Team DBs" || server.ServeMode != "http" || server.Port != 9090 {
		t.Fatalf("server.yml settings not used, or a team file's server block leaked in: %+v", server)
	}
	if server.Version != spec.DefaultServerVersion {
		t.Fatalf("missing server fields should get defaults, got %+v", server)
	}
}

func TestLoadConfigChoosesMode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "spec-teamA.yml", teamASpec)
	single := writeSpec(t, t.TempDir(), "spec.yaml", "single")
	t.Setenv("DBMCP_SPEC", "")
	t.Setenv("DBMCP_SPEC_DIR", "")

	if _, err := spec.LoadConfig(single, dir); err == nil {
		t.Fatal("passing both -spec and -spec-dir must be an error")
	}

	cfg, err := spec.LoadConfig("", dir)
	if err != nil || cfg.Dir != dir {
		t.Fatalf("-spec-dir should load the directory: %+v, %v", cfg, err)
	}

	t.Setenv("DBMCP_SPEC_DIR", dir)
	cfg, err = spec.LoadConfig("", "")
	if err != nil || cfg.Dir != dir {
		t.Fatalf("DBMCP_SPEC_DIR should load the directory: %+v, %v", cfg, err)
	}

	t.Setenv("DBMCP_SPEC", single)
	cfg, err = spec.LoadConfig("", "")
	if err != nil || cfg.Dir != "" || cfg.Spec.Connections[0].Name != "single" {
		t.Fatalf("DBMCP_SPEC should win over DBMCP_SPEC_DIR: %+v, %v", cfg, err)
	}

	cfg, err = spec.LoadConfig(single, "")
	if err != nil || cfg.Dir != "" {
		t.Fatalf("-spec should load a single file: %+v, %v", cfg, err)
	}
}

func TestSingleFileTeamIsMetadataOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.yaml")
	writeFile(t, filepath.Dir(path), "spec.yaml", "team: teamA\n"+teamASpec)

	cfg, err := spec.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	c := cfg.Connections[0]
	if c.Name != "cache" || c.Team != "teamA" {
		t.Fatalf("single-file team should label without prefixing, got name=%q team=%q", c.Name, c.Team)
	}
}
