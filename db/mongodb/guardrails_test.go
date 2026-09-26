package mongodb

import (
	"context"
	"strings"
	"testing"

	"dbmcp/access"
	"dbmcp/db"
	"dbmcp/spec"
)

func TestWritesDeniedBeforeDatabaseAccess(t *testing.T) {
	for _, mode := range []access.Mode{access.ModeReadOnly, "", "invalid"} {
		a := &Adapter{Meta: db.Meta{Conn: spec.Connection{AccessMode: mode}}}
		ctx := context.Background()
		calls := []func() error{
			func() error { _, err := a.Insert(ctx, "db", "c", `{}`); return err },
			func() error { _, err := a.Update(ctx, "db", "c", `{}`, `{"$set":{"x":1}}`, true); return err },
			func() error { _, err := a.Delete(ctx, "db", "c", `{}`, true); return err },
		}
		for _, call := range calls {
			if err := call(); err == nil || !strings.Contains(err.Error(), "does not allow write") {
				t.Fatalf("%s: %v", mode, err)
			}
		}
	}
	for _, mode := range []access.Mode{access.ModeReadOnly, access.ModeReadWrite, access.ModeAdmin} {
		a := &Adapter{Meta: db.Meta{Conn: spec.Connection{AccessMode: mode}}}
		_, err := a.Aggregate(context.Background(), "db", "c", `[{"$out":"backup"}]`)
		if err == nil || !strings.Contains(err.Error(), "only allows read") {
			t.Fatalf("%s: %v", mode, err)
		}
	}
}
