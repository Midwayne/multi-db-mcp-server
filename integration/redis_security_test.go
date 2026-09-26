package integration

import (
	"fmt"
	"strings"
	"testing"

	"dbmcp/server"
	"github.com/alicebob/miniredis/v2"
)

func TestRedisProtocolAndPrivilegeBoundaries(t *testing.T) {
	srv := miniredis.RunT(t)
	srv.Set("victim", "unchanged")
	uri := "redis://" + srv.Addr() + "/0"
	app := newLiveApp(t, fmt.Sprintf(`
connections:
  - {name: ro, type: redis, uri: %q, access: read_only}
  - {name: rw, type: redis, uri: %q, access: read_write}
  - {name: admin, type: redis, uri: %q, access: admin}
`, uri, uri, uri))
	cl := newMCPClient(t, app)
	for _, name := range []string{"ro", "rw"} {
		for _, tc := range []struct {
			cmd  string
			args []string
		}{
			{"AUTH", []string{"default", "password"}},
			{"HELLO", []string{"3", "AUTH", "default", "password"}},
			{"ACL", []string{"SETUSER", "default", "+@all"}},
			{"CONFIG", []string{"SET", "dir", "/tmp"}},
			{"SELECT", []string{"1"}},
			{"EVAL", []string{`return redis.call('SET','victim','changed')`, "0"}},
			{"EVALSHA", []string{"0000000000000000000000000000000000000000", "0"}},
			{"FUNCTION", []string{"LOAD", "code"}},
			{"FCALL", []string{"write", "0"}},
			{"MULTI", nil}, {"EXEC", nil}, {"FLUSHALL", nil},
			{"SLOWLOG", []string{"reset"}}, {"MEMORY", []string{"purge"}},
			{"GET\r\nSET victim changed", nil}, {"GET\x00SET", nil},
		} {
			t.Run(name+"/"+tc.cmd, func(t *testing.T) {
				err := callToolError(t, cl, server.ToolRedisCommand, map[string]any{
					"connection": name, "command": tc.cmd, "args": tc.args, "access": "admin",
				})
				if !strings.Contains(err, "does not allow admin") {
					t.Fatalf("request reached driver: %s", err)
				}
			})
		}
	}
	// Redis uses RESP length-delimited arguments. Protocol-looking key content
	// must stay data and cannot become another command.
	injectedKey := "safe\r\nSET victim changed\r\n"
	srv.Set(injectedKey, "literal value")
	value := callToolText(t, cl, server.ToolRedisCommand, map[string]any{
		"connection": "ro", "command": "GET", "args": []string{injectedKey},
	})
	if !strings.Contains(value, "literal value") {
		t.Fatalf("key was not treated literally: %s", value)
	}
	if got, _ := srv.Get("victim"); got != "unchanged" {
		t.Fatalf("victim changed to %q", got)
	}
	// An administrator can deliberately mutate; the same globally registered
	// tool must still enforce each caller-selected connection's access mode.
	callToolText(t, cl, server.ToolRedisCommand, map[string]any{"connection": "admin", "command": "SET", "args": []string{"permitted", "yes"}})
}
