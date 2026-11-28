package spec_test

// Compatibility tests: they lock how existing single-file specs load today,
// so new features (such as a spec directory) cannot change behaviour for
// users who pass -spec, set DBMCP_SPEC, or rely on the default file names.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"dbmcp/internal/golden"
	"dbmcp/spec"

	_ "dbmcp/connect"
)

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)`)

// exampleSpecs returns every spec file shipped with the repository.
func exampleSpecs(t *testing.T) []string {
	t.Helper()

	recipes, err := filepath.Glob(filepath.Join(repoRoot(t), "examples", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return append([]string{filepath.Join(repoRoot(t), "spec.example.yaml")}, recipes...)
}

// unsetReferencedEnv clears every ${VAR} the file names, so ${VAR:-default}
// resolves to its default no matter what the developer's shell exports.
func unsetReferencedEnv(t *testing.T, path string) {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, match := range envRef.FindAllStringSubmatch(string(raw), -1) {
		t.Setenv(match[1], "")
		os.Unsetenv(match[1])
	}
}

func TestExampleSpecsNormalizeAsBefore(t *testing.T) {
	for _, path := range exampleSpecs(t) {
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))

		t.Run(name, func(t *testing.T) {
			unsetReferencedEnv(t, path)

			cfg, err := spec.Load(path)
			if err != nil {
				t.Fatalf("Load %s: %v", path, err)
			}

			snapshot := filepath.Join("testdata", "golden", name+".json")
			golden.Check(t, snapshot, view(reflect.ValueOf(cfg)))
		})
	}
}

// view turns a spec into plain data, including the normalized fields that
// carry json:"-" tags, so the snapshot records every resolved value.
func view(v reflect.Value) any {
	if v.Type() == reflect.TypeOf(time.Duration(0)) {
		return time.Duration(v.Int()).String()
	}

	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}

		return view(v.Elem())
	case reflect.Struct:
		return viewStruct(v)
	case reflect.Slice:
		out := make([]any, v.Len())
		for i := range out {
			out[i] = view(v.Index(i))
		}

		return out
	case reflect.Map:
		out := make(map[string]any, v.Len())
		for _, key := range v.MapKeys() {
			out[key.String()] = view(v.MapIndex(key))
		}

		return out
	default:
		return v.Interface()
	}
}

func viewStruct(v reflect.Value) map[string]any {
	out := make(map[string]any, v.NumField())

	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		if !field.IsExported() {
			continue
		}

		out[field.Name] = view(v.Field(i))
	}

	return out
}

func writeSpec(t *testing.T, dir, name, connection string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	body := "connections:\n  - name: " + connection + "\n    type: redis\n    uri: redis://localhost:6379/0\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func loadedName(t *testing.T, path string) string {
	t.Helper()

	cfg, err := spec.Load(path)
	if err != nil {
		t.Fatalf("Load(%q): %v", path, err)
	}

	return cfg.Connections[0].Name
}

func TestResolvePathPrefersExplicitPathOverEnv(t *testing.T) {
	dir := t.TempDir()
	explicit := writeSpec(t, dir, "explicit.yaml", "explicit")
	fromEnv := writeSpec(t, dir, "env.yaml", "env")
	t.Setenv("DBMCP_SPEC", fromEnv)

	if got := loadedName(t, explicit); got != "explicit" {
		t.Fatalf("explicit -spec should win over DBMCP_SPEC, loaded %q", got)
	}

	if got := loadedName(t, ""); got != "env" {
		t.Fatalf("DBMCP_SPEC should be used without -spec, loaded %q", got)
	}
}

func TestResolvePathDefaultFileOrder(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("DBMCP_SPEC", "")

	writeSpec(t, dir, "spec.yml", "yml")
	if got := loadedName(t, ""); got != "yml" {
		t.Fatalf("spec.yml should load when it is the only default, loaded %q", got)
	}

	writeSpec(t, dir, "spec.yaml", "yaml")
	if got := loadedName(t, ""); got != "yaml" {
		t.Fatalf("spec.yaml should win over spec.yml, loaded %q", got)
	}
}

func TestResolvePathErrorsWithoutSpec(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("DBMCP_SPEC", "")

	_, err := spec.Load("")
	if err == nil || !strings.Contains(err.Error(), "no spec file found") {
		t.Fatalf("expected the no-spec error, got %v", err)
	}
}

func TestUnknownFieldsAreIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.yaml")
	body := "team: teamA\nconnections:\n  - name: cache\n    type: redis\n    uri: redis://localhost:6379/0\n    description: shared cache\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := loadedName(t, path); got != "cache" {
		t.Fatalf("a spec with fields this version does not know should still load, got %q", got)
	}
}
