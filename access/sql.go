package access

import (
	"fmt"
	"strings"
)

// ClassifySQL is a conservative statement filter, not an authorization boundary.
// PostgreSQL also enforces read-only transactions and single-statement execution.
func ClassifySQL(sql string) (Operation, error) {
	tokens, err := sqlTokens(sql)
	if err != nil {
		return "", err
	}
	if len(tokens) == 0 {
		return "", fmt.Errorf("empty SQL statement")
	}
	for i, token := range tokens {
		if token == ";" {
			if i != len(tokens)-1 {
				return "", fmt.Errorf("multiple SQL statements are not allowed")
			}
			tokens = tokens[:i]
		}
	}
	if len(tokens) == 0 {
		return "", fmt.Errorf("empty SQL statement")
	}
	return classifySQLTokens(tokens)
}

func classifySQLTokens(t []string) (Operation, error) {
	if len(t) == 0 {
		return "", fmt.Errorf("missing SQL statement")
	}
	switch t[0] {
	case "WITH":
		i := 1
		if i < len(t) && t[i] == "RECURSIVE" {
			i++
		}
		op := OpRead
		for {
			if i >= len(t) {
				return "", fmt.Errorf("invalid WITH clause")
			}
			i++ // CTE name (including quoted names).
			if i < len(t) && t[i] == "(" {
				end, err := sqlParenEnd(t, i)
				if err != nil {
					return "", err
				}
				i = end + 1
			}
			if i >= len(t) || t[i] != "AS" {
				return "", fmt.Errorf("invalid WITH clause")
			}
			i++
			if i < len(t) && t[i] == "NOT" {
				i++
			}
			if i < len(t) && t[i] == "MATERIALIZED" {
				i++
			}
			end, err := sqlParenEnd(t, i)
			if err != nil {
				return "", err
			}
			inner, err := classifySQLTokens(t[i+1 : end])
			if err != nil {
				return "", err
			}
			op = strongerSQLOperation(op, inner)
			i = end + 1
			if i < len(t) && t[i] == "," {
				i++
				continue
			}
			main, err := classifySQLTokens(t[i:])
			if err != nil {
				return "", err
			}
			return strongerSQLOperation(op, main), nil
		}
	case "EXPLAIN":
		i := 1
		if i < len(t) && t[i] == "(" {
			end, err := sqlParenEnd(t, i)
			if err != nil {
				return "", err
			}
			i = end + 1
		} else {
			for i < len(t) && (t[i] == "ANALYZE" || t[i] == "VERBOSE") {
				i++
			}
		}
		// Conservatively require the underlying operation's permission even when
		// ANALYZE is absent; options must never hide a write from a read tool.
		return classifySQLTokens(t[i:])
	case "SELECT", "VALUES", "TABLE":
		depth := 0
		for i, word := range t {
			switch word {
			case "(":
				depth++
			case ")":
				depth--
			}
			// Keywords are also legal aliases and qualified identifiers. Only
			// recognize SELECT INTO and locking clauses in syntactic positions.
			if i > 0 && (t[i-1] == "AS" || t[i-1] == ".") {
				continue
			}
			if word == "INTO" && depth == 0 {
				return OpAdmin, nil
			}
			if word == "FOR" && sqlLockingClause(t[i+1:]) {
				return OpWrite, nil
			}
		}
		return OpRead, nil
	case "COPY":
		// COPY can access server files and run shell programs; it is not ordinary DML.
		return OpAdmin, nil
	case "SHOW":
		return OpRead, nil
	case "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "UPSERT":
		return OpWrite, nil
	default:
		return OpAdmin, nil
	}
}

func sqlLockingClause(t []string) bool {
	if len(t) == 0 {
		return false
	}
	if t[0] == "UPDATE" || t[0] == "SHARE" {
		return true
	}
	if len(t) >= 2 && t[0] == "KEY" && t[1] == "SHARE" {
		return true
	}
	return len(t) >= 3 && t[0] == "NO" && t[1] == "KEY" && t[2] == "UPDATE"
}

func strongerSQLOperation(a, b Operation) Operation {
	if a == OpAdmin || b == OpAdmin {
		return OpAdmin
	}
	if a == OpWrite || b == OpWrite {
		return OpWrite
	}
	return OpRead
}

func sqlParenEnd(t []string, start int) (int, error) {
	if start >= len(t) || t[start] != "(" {
		return 0, fmt.Errorf("expected SQL parentheses")
	}
	depth := 0
	for i := start; i < len(t); i++ {
		if t[i] == "(" {
			depth++
		}
		if t[i] == ")" {
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("unterminated SQL parentheses")
}

// sqlTokens hides quoted contents and handles PostgreSQL nested comments,
// dollar-quoted strings, escape strings, and positional bind parameters.
func sqlTokens(sql string) ([]string, error) {
	var tokens []string
	for i := 0; i < len(sql); {
		c := sql[i]
		if strings.ContainsRune(" \t\r\n\f\v", rune(c)) {
			i++
			continue
		}
		if strings.HasPrefix(sql[i:], "--") {
			for i < len(sql) && sql[i] != '\n' && sql[i] != '\r' {
				i++
			}
			continue
		}
		if strings.HasPrefix(sql[i:], "/*") {
			depth := 1
			i += 2
			for i < len(sql) && depth > 0 {
				if strings.HasPrefix(sql[i:], "/*") {
					depth++
					i += 2
				} else if strings.HasPrefix(sql[i:], "*/") {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth != 0 {
				return nil, fmt.Errorf("unterminated SQL comment")
			}
			continue
		}
		escape := (c == 'e' || c == 'E') && i+1 < len(sql) && sql[i+1] == '\''
		if escape {
			i++
			c = sql[i]
		}
		if c == '\'' || c == '"' {
			quote := c
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == '\\' && quote == '\'' {
					// Ordinary backslash strings depend on session settings; require E''
					// or bind parameters to avoid ambiguous statement boundaries.
					if !escape {
						return nil, fmt.Errorf("use E strings or bind parameters for backslashes")
					}
					i += 2
					continue
				}
				if sql[i] == quote {
					i++
					if i < len(sql) && sql[i] == quote {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated SQL quote")
			}
			tokens = append(tokens, "<quoted>")
			continue
		}
		if c == '$' {
			j := i + 1
			if j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
					j++
				}
				tokens = append(tokens, "<parameter>")
				i = j
				continue
			}
			for j < len(sql) && (sqlIdent(sql[j]) && sql[j] != '$') {
				j++
			}
			if j < len(sql) && sql[j] == '$' {
				tag := sql[i : j+1]
				end := strings.Index(sql[j+1:], tag)
				if end < 0 {
					return nil, fmt.Errorf("unterminated SQL dollar quote")
				}
				i = j + 1 + end + len(tag)
				tokens = append(tokens, "<quoted>")
				continue
			}
		}
		if sqlIdent(c) {
			start := i
			i++
			for i < len(sql) && sqlIdent(sql[i]) {
				i++
			}
			tokens = append(tokens, strings.ToUpper(sql[start:i]))
			continue
		}
		tokens = append(tokens, string(c))
		i++
	}
	return tokens, nil
}

func sqlIdent(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 128
}
