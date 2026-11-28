package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const specDirEnvVar = "DBMCP_SPEC_DIR"

// TeamSeparator joins a team and a connection name in a spec directory.
const TeamSeparator = "."

var teamName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// serverFileStems name the optional file in a spec directory that holds only
// the server block (name, version, serve_mode, port).
var serverFileStems = map[string]bool{"server": true}

// FileError is a spec file in a directory that was skipped, and why.
type FileError struct {
	File  string `json:"file"`
	Team  string `json:"team,omitempty"`
	Error string `json:"error"`
}

// Config is what the server runs with: one spec, plus the files a spec
// directory skipped. Dir is empty in single-file mode.
type Config struct {
	Spec       *Spec
	Dir        string
	FileErrors []FileError
}

// LoadConfig picks single-file or directory mode. An explicit -spec wins,
// then -spec-dir, then DBMCP_SPEC, then DBMCP_SPEC_DIR, then the default
// spec file names. Passing both flags is an error.
func LoadConfig(specPath, specDir string) (*Config, error) {
	specPath = strings.TrimSpace(specPath)
	specDir = strings.TrimSpace(specDir)

	if specPath != "" && specDir != "" {
		return nil, fmt.Errorf("pass either -spec or -spec-dir, not both")
	}

	if specDir == "" && specPath == "" && strings.TrimSpace(os.Getenv(specEnvVar)) == "" {
		specDir = strings.TrimSpace(os.Getenv(specDirEnvVar))
	}

	if specDir != "" {
		return LoadDir(specDir)
	}

	sp, err := Load(specPath)
	if err != nil {
		return nil, err
	}

	return &Config{Spec: sp}, nil
}

// LoadDir loads every spec file in dir as one team. A file that fails to load
// is skipped and reported in FileErrors; the server still starts with the
// other teams. It fails only when no team loads.
func LoadDir(dir string) (*Config, error) {
	files, serverFile, err := specFiles(dir)
	if err != nil {
		return nil, err
	}

	merged := &Spec{}
	if serverFile != "" {
		if err := loadServerFile(serverFile, merged); err != nil {
			return nil, err
		}
	}
	if err := merged.Server.normalize(); err != nil {
		return nil, fmt.Errorf("server settings: %w", err)
	}
	applyMergedDefaults(merged)

	cfg := &Config{Spec: merged, Dir: dir}
	teams := map[string]string{}
	for _, path := range files {
		addTeamFile(cfg, teams, path)
	}

	if len(merged.Connections) == 0 {
		return nil, noTeamsError(dir, cfg.FileErrors)
	}

	return cfg, nil
}

func specFiles(dir string) (files []string, serverFile string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", fmt.Errorf("read spec directory: %w", err)
	}

	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if entry.IsDir() || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
			continue
		}

		path := filepath.Join(dir, entry.Name())
		if serverFileStems[strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))] {
			serverFile = path
			continue
		}

		files = append(files, path)
	}
	sort.Strings(files)

	if len(files) == 0 {
		return nil, "", fmt.Errorf("spec directory %s has no .yaml, .yml or .json spec files", dir)
	}

	return files, serverFile, nil
}

func loadServerFile(path string, merged *Spec) error {
	sp, err := readSpecFile(path)
	if err != nil {
		return err
	}

	merged.Server = sp.Server
	return nil
}

// applyMergedDefaults fills the merged spec's defaults for readers of
// Spec.Defaults. Each connection was already normalized with its own file's
// defaults, so these never override a team's settings.
func applyMergedDefaults(merged *Spec) {
	merged.Defaults.Access = DefaultAccess
	merged.Defaults.MaxRows = DefaultMaxRows
}

func addTeamFile(cfg *Config, teams map[string]string, path string) {
	sp, team, err := loadTeamFile(path)
	if err == nil {
		if previous, taken := teams[team]; taken {
			err = fmt.Errorf("team %q is already defined by %s", team, filepath.Base(previous))
		}
	}

	if err != nil {
		cfg.FileErrors = append(cfg.FileErrors, FileError{File: filepath.Base(path), Team: team, Error: err.Error()})
		return
	}

	teams[team] = path
	cfg.Spec.Connections = append(cfg.Spec.Connections, sp.Connections...)
}

// loadTeamFile loads one team's spec, normalized with its own defaults, and
// scopes its connections: names gain the team prefix, and the file's tools
// list applies to its connections only.
func loadTeamFile(path string) (*Spec, string, error) {
	sp, err := readSpecFile(path)
	if err != nil {
		return nil, fileTeam(path), err
	}

	team := strings.TrimSpace(sp.Team)
	if team == "" {
		team = fileTeam(path)
	}
	if !teamName.MatchString(team) {
		return nil, team, fmt.Errorf("team name %q must use only letters, digits, _ and -", team)
	}

	// One unreachable team must not stop the others.
	if sp.Defaults.FailOnConnectError == nil {
		sp.Defaults.FailOnConnectError = boolPtr(false)
	}

	sp.Team = team
	if err := sp.normalizeBody(); err != nil {
		return nil, team, err
	}

	for i := range sp.Connections {
		c := &sp.Connections[i]
		c.Team = team
		c.Name = team + TeamSeparator + c.Name
		c.ScopeTools = sp.Tools
	}

	return sp, team, nil
}

// fileTeam derives a team from a file name: spec-teamA.yml -> teamA.
func fileTeam(path string) string {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return strings.TrimPrefix(stem, "spec-")
}

func readSpecFile(path string) (*Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read spec %s: %w", path, err)
	}

	return parse(path, []byte(expandEnv(string(raw))))
}

func noTeamsError(dir string, problems []FileError) error {
	lines := make([]string, 0, len(problems))
	for _, p := range problems {
		lines = append(lines, fmt.Sprintf("%s: %s", p.File, p.Error))
	}

	return fmt.Errorf("no team in %s loaded:\n  %s", dir, strings.Join(lines, "\n  "))
}

func boolPtr(v bool) *bool { return &v }
