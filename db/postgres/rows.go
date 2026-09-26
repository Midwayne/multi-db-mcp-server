package postgres

import (
	"time"

	"dbmcp/db"

	"github.com/jackc/pgx/v5"
)

func collectRows(rows pgx.Rows, max int) (*db.QueryResult, error) {
	fields := rows.FieldDescriptions()
	columns := make([]string, len(fields))
	for i, f := range fields {
		columns[i] = f.Name
	}
	var out []map[string]any
	truncated := false
	for rows.Next() {
		if max > 0 && len(out) >= max {
			truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, col := range columns {
			row[col] = jsonFriendly(vals[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &db.QueryResult{Columns: columns, Rows: out, RowCount: len(out), Truncated: truncated}, nil
}

func jsonFriendly(v any) any {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case time.Time:
		return t.Format(time.RFC3339Nano)
	default:
		return v
	}
}
