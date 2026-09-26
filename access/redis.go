package access

import "strings"

// Redis command classification. Unknown commands are treated as admin so a
// read-only connection cannot run them by accident.
var redisReadCommands = map[string]struct{}{
	"GET": {}, "MGET": {}, "GETRANGE": {}, "GETBIT": {}, "STRLEN": {},
	"EXISTS": {}, "TYPE": {}, "TTL": {}, "PTTL": {}, "DUMP": {},
	"KEYS": {}, "SCAN": {}, "RANDOMKEY": {}, "MEMORY": {},
	"HGET": {}, "HMGET": {}, "HGETALL": {}, "HEXISTS": {}, "HKEYS": {},
	"HVALS": {}, "HLEN": {}, "HSCAN": {}, "HSTRLEN": {},
	"LRANGE": {}, "LINDEX": {}, "LLEN": {}, "LPOS": {},
	"SCARD": {}, "SISMEMBER": {}, "SMISMEMBER": {}, "SMEMBERS": {},
	"SSCAN": {}, "SRANDMEMBER": {}, "SDIFF": {}, "SINTER": {}, "SUNION": {},
	"ZCARD": {}, "ZCOUNT": {}, "ZRANGE": {}, "ZRANGEBYSCORE": {}, "ZRANGEBYLEX": {},
	"ZRANK": {}, "ZREVRANK": {}, "ZREVRANGE": {}, "ZREVRANGEBYSCORE": {},
	"ZSCORE": {}, "ZMSCORE": {}, "ZSCAN": {}, "ZLEXCOUNT": {},
	"XLEN": {}, "XRANGE": {}, "XREVRANGE": {}, "XINFO": {}, "XPENDING": {}, "XREAD": {},
	"PING": {}, "ECHO": {}, "INFO": {}, "DBSIZE": {}, "TIME": {}, "LASTSAVE": {},
	"ROLE": {}, "SLOWLOG": {}, "COMMAND": {}, "OBJECT": {},
	"BITCOUNT": {}, "BITPOS": {}, "GEOHASH": {}, "GEOPOS": {}, "GEODIST": {},
	"GEOSEARCH": {}, "STRALGO": {}, "JSON.GET": {}, "JSON.TYPE": {},
	"JSON.OBJKEYS": {}, "JSON.OBJLEN": {}, "JSON.ARRLEN": {}, "JSON.STRLEN": {},
	"FT.SEARCH": {}, "FT.INFO": {}, "FT.AGGREGATE": {},
}

var redisWriteCommands = map[string]struct{}{
	"SET": {}, "SETNX": {}, "SETEX": {}, "PSETEX": {}, "MSET": {}, "MSETNX": {},
	"APPEND": {}, "INCR": {}, "INCRBY": {}, "INCRBYFLOAT": {}, "DECR": {}, "DECRBY": {},
	"GETSET": {}, "SETBIT": {}, "SETRANGE": {}, "GETDEL": {}, "GETEX": {},
	"DEL": {}, "UNLINK": {}, "EXPIRE": {}, "EXPIREAT": {}, "PEXPIRE": {}, "PEXPIREAT": {},
	"PERSIST": {}, "RENAME": {}, "RENAMENX": {}, "MOVE": {}, "COPY": {}, "RESTORE": {},
	"HSET": {}, "HSETNX": {}, "HMSET": {}, "HINCRBY": {}, "HINCRBYFLOAT": {}, "HDEL": {},
	"LPUSH": {}, "LPUSHX": {}, "RPUSH": {}, "RPUSHX": {}, "LPOP": {}, "RPOP": {},
	"LSET": {}, "LTRIM": {}, "LINSERT": {}, "LMOVE": {}, "RPOPLPUSH": {}, "BLPOP": {},
	"BRPOP": {}, "BRPOPLPUSH": {},
	"SADD": {}, "SREM": {}, "SPOP": {}, "SMOVE": {}, "SDIFFSTORE": {}, "SINTERSTORE": {}, "SUNIONSTORE": {},
	"ZADD": {}, "ZINCRBY": {}, "ZREM": {}, "ZREMRANGEBYRANK": {}, "ZREMRANGEBYSCORE": {},
	"ZREMRANGEBYLEX": {}, "ZUNIONSTORE": {}, "ZINTERSTORE": {}, "ZDIFFSTORE": {}, "ZPOPMIN": {}, "ZPOPMAX": {},
	"XADD": {}, "XDEL": {}, "XTRIM": {}, "XGROUP": {}, "XACK": {}, "XCLAIM": {}, "XAUTOCLAIM": {}, "XREADGROUP": {},
	"TOUCH": {}, "PFCOUNT": {}, "PFADD": {}, "PFMERGE": {}, "GEOADD": {}, "BITOP": {},
	"JSON.SET": {}, "JSON.DEL": {}, "JSON.ARRAPPEND": {}, "JSON.ARRINSERT": {},
	"JSON.ARRPOP": {}, "JSON.ARRTRIM": {}, "JSON.NUMINCRBY": {},
}

var redisAdminCommands = map[string]struct{}{
	"FLUSHDB": {}, "FLUSHALL": {}, "SWAPDB": {}, "SELECT": {},
	"CONFIG": {}, "SHUTDOWN": {}, "SLAVEOF": {}, "REPLICAOF": {},
	"DEBUG": {}, "MONITOR": {}, "MIGRATE": {}, "CLUSTER": {},
	"ACL": {}, "MODULE": {}, "SCRIPT": {}, "EVAL": {}, "EVALSHA": {},
	"FUNCTION": {}, "LATENCY": {}, "REPLCONF": {}, "PSYNC": {}, "SYNC": {},
	"BGSAVE": {}, "SAVE": {}, "BGREWRITEAOF": {}, "CLIENT": {},
	"FT.CREATE": {}, "FT.DROPINDEX": {}, "FT.ALTER": {},
}

// ClassifyRedis checks the exact command token and its subcommand arguments.
func ClassifyRedis(command string, args ...string) Operation {
	cmd := strings.ToUpper(strings.TrimSpace(command))
	if cmd == "" {
		return OpAdmin
	}
	// The adapter sends one command token; embedded arguments are invalid.
	if len(strings.Fields(cmd)) != 1 {
		return OpAdmin
	}
	// Container commands must be classified by subcommand, failing closed
	// for missing or future subcommands.
	if cmd == "COMMAND" && len(args) == 0 {
		return OpRead
	}
	if allowed, ok := redisReadSubcommands[cmd]; ok {
		if len(args) > 0 {
			for _, sub := range allowed {
				if strings.EqualFold(args[0], sub) {
					return OpRead
				}
			}
		}
		return OpAdmin
	}
	if _, ok := redisReadCommands[cmd]; ok {
		return OpRead
	}
	if _, ok := redisWriteCommands[cmd]; ok {
		return OpWrite
	}
	if _, ok := redisAdminCommands[cmd]; ok {
		return OpAdmin
	}
	return OpAdmin
}

var redisReadSubcommands = map[string][]string{
	"MEMORY":  {"DOCTOR", "HELP", "MALLOC-STATS", "STATS", "USAGE"},
	"SLOWLOG": {"GET", "LEN", "HELP"},
	"XINFO":   {"CONSUMERS", "GROUPS", "STREAM", "HELP"},
	"OBJECT":  {"ENCODING", "FREQ", "IDLETIME", "REFCOUNT", "HELP"},
	"COMMAND": {"COUNT", "DOCS", "GETKEYS", "GETKEYSANDFLAGS", "INFO", "LIST", "HELP"},
	"STRALGO": {"LCS"},
}
