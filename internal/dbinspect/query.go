package dbinspect

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

// executeSQL runs an ad-hoc query with optional read-only transaction enforcement,
// statement timeout, and row-cap protection.
func executeSQL(ctx context.Context, db *sql.DB, engine instance.Engine, sqlText string, opts QueryOptions) (QueryResult, error) {
	q := sanitizeSQL(sqlText)
	if q == "" {
		return QueryResult{}, errors.New("SQL query cannot be empty")
	}
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = 1000
	}

	start := time.Now()
	res := QueryResult{
		ReadOnly: opts.ReadOnly,
	}

	// Enforce read-only at the database transaction level so DML/DDL is rejected server-side!
	var (
		rows *sql.Rows
		err  error
	)
	if opts.ReadOnly {
		tx, txErr := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if txErr != nil {
			// Fallback guard if driver doesn't support BeginTx(ReadOnly)
			if isLikelyWriteStatement(q) {
				return res, errors.New("write statement blocked by --read-only mode")
			}
			rows, err = db.QueryContext(ctx, q)
		} else {
			defer func() { _ = tx.Rollback() }()
			rows, err = tx.QueryContext(ctx, q)
		}
	} else {
		rows, err = db.QueryContext(ctx, q)
	}

	if err != nil {
		return res, fmt.Errorf("executing %s query: %w", engine, err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return res, fmt.Errorf("reading result columns: %w", err)
	}
	res.Columns = cols

	rawVals := make([]any, len(cols))
	scanArgs := make([]any, len(cols))
	for i := range rawVals {
		scanArgs[i] = &rawVals[i]
	}

	for rows.Next() {
		if len(res.Rows) >= opts.MaxRows {
			res.Truncated = true
			break
		}
		if err := rows.Scan(scanArgs...); err != nil {
			return res, fmt.Errorf("scanning row: %w", err)
		}
		rowStrs := make([]string, len(cols))
		for i, v := range rawVals {
			rowStrs[i] = formatCell(v)
		}
		res.Rows = append(res.Rows, rowStrs)
	}
	if err := rows.Err(); err != nil {
		return res, err
	}

	res.RowCount = len(res.Rows)
	res.DurationMs = math.Round(float64(time.Since(start).Microseconds())/10.0) / 100.0
	return res, nil
}

// WriteCSV writes a QueryResult in RFC 4180 CSV format.
func WriteCSV(w io.Writer, res QueryResult) error {
	cw := csv.NewWriter(w)
	if len(res.Columns) > 0 {
		if err := cw.Write(res.Columns); err != nil {
			return err
		}
	}
	for _, r := range res.Rows {
		if err := cw.Write(r); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func formatCell(v any) string {
	switch val := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(val)
	case time.Time:
		return val.UTC().Format(time.RFC3339)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", val))
	}
}
