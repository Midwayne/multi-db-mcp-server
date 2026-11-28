package golden

import (
	"strings"
	"testing"
)

func TestDiffAllowsAddedKeys(t *testing.T) {
	want := map[string]any{"name": "app", "nested": map[string]any{"a": 1.0}}
	got := map[string]any{"name": "app", "team": "teamA", "nested": map[string]any{"a": 1.0, "b": 2.0}}

	if problems := Diff(want, got); len(problems) != 0 {
		t.Fatalf("added keys should be compatible, got %v", problems)
	}
}

func TestDiffReportsRemovedAndChangedValues(t *testing.T) {
	want := map[string]any{"name": "app", "access": "read_only"}
	got := map[string]any{"access": "read_write"}

	problems := Diff(want, got)
	joined := strings.Join(problems, "\n")

	if len(problems) != 2 || !strings.Contains(joined, "$.name: missing") || !strings.Contains(joined, "$.access: want read_only") {
		t.Fatalf("expected a missing and a changed value, got %v", problems)
	}
}

func TestDiffRequiresSameArrayLength(t *testing.T) {
	want := map[string]any{"required": []any{"connection"}}
	got := map[string]any{"required": []any{"connection", "sql"}}

	if problems := Diff(want, got); len(problems) != 1 {
		t.Fatalf("a new required argument must be reported, got %v", problems)
	}
}
