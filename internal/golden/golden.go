// Package golden compares test output with committed JSON snapshots.
//
// The comparison is a compatibility check, not an equality check. Every
// object key recorded in a snapshot must still be present with the same
// value, but new keys may appear. Arrays must keep their length and order.
// That matches the server's promise to existing integrations: fields and
// tools can be added, never removed, renamed or changed.
//
// Run `go test ./... -update` to rewrite the snapshots. Only do that for a
// deliberate, reviewed change to existing behaviour.
package golden

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden snapshot files")

// Check compares actual, as JSON, with the snapshot at path.
func Check(t *testing.T, path string, actual any) {
	t.Helper()

	got, err := normalize(actual)
	if err != nil {
		t.Fatalf("encode actual: %v", err)
	}

	if *update {
		write(t, path, got)
		return
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot %s (run with -update to create it): %v", path, err)
	}

	var want any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("parse snapshot %s: %v", path, err)
	}

	for _, problem := range Diff(want, got) {
		t.Errorf("%s: %s", filepath.Base(path), problem)
	}
}

// Diff lists every way got fails to keep what want recorded.
func Diff(want, got any) []string {
	var problems []string
	diff("$", want, got, &problems)

	return problems
}

func diff(at string, want, got any, problems *[]string) {
	switch w := want.(type) {
	case map[string]any:
		diffObject(at, w, got, problems)
	case []any:
		diffArray(at, w, got, problems)
	default:
		if !reflect.DeepEqual(want, got) {
			*problems = append(*problems, fmt.Sprintf("%s: want %v, got %v", at, want, got))
		}
	}
}

func diffObject(at string, want map[string]any, got any, problems *[]string) {
	g, ok := got.(map[string]any)
	if !ok {
		*problems = append(*problems, fmt.Sprintf("%s: want an object, got %T", at, got))
		return
	}

	keys := make([]string, 0, len(want))
	for key := range want {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		value, present := g[key]
		if !present {
			*problems = append(*problems, fmt.Sprintf("%s.%s: missing", at, key))
			continue
		}

		diff(at+"."+key, want[key], value, problems)
	}
}

func diffArray(at string, want []any, got any, problems *[]string) {
	g, ok := got.([]any)
	if !ok {
		*problems = append(*problems, fmt.Sprintf("%s: want an array, got %T", at, got))
		return
	}

	if len(g) != len(want) {
		*problems = append(*problems, fmt.Sprintf("%s: want %d items, got %d", at, len(want), len(g)))
		return
	}

	for i := range want {
		diff(fmt.Sprintf("%s[%d]", at, i), want[i], g[i], problems)
	}
}

// normalize round-trips a value through JSON so it compares like a snapshot.
func normalize(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}

	return out, nil
}

func write(t *testing.T, path string, v any) {
	t.Helper()

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create snapshot dir: %v", err)
	}

	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write snapshot %s: %v", path, err)
	}
}
