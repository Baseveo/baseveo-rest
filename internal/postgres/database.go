// Package postgres implements tables.Database: it reads table descriptions from the catalog
// and runs statements as the caller's role.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/baseveo/baseveo-go/callerrole"
	"github.com/baseveo/baseveo-rest/internal/query"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// Database runs API statements against one schema.
type Database struct {
	pool             *pgxpool.Pool
	schema           string
	statementTimeout time.Duration
}

// NewDatabase exposes the tables and views of schema. Each statement is cancelled after statementTimeout.
func NewDatabase(pool *pgxpool.Pool, schema string, statementTimeout time.Duration) *Database {
	return &Database{pool: pool, schema: schema, statementTimeout: statementTimeout}
}

// Table reads the columns of a table or view of the API schema from the catalog. It is read on
// every request, so schema changes apply at once.
func (database *Database) Table(ctx context.Context, name string) (query.Table, error) {
	rows, err := database.pool.Query(ctx, `
		SELECT attribute.attname, format_type(attribute.atttypid, attribute.atttypmod)
		FROM pg_catalog.pg_class AS relation
		JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid
		WHERE namespace.nspname = $1
		  AND relation.relname = $2
		  AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
		  AND attribute.attnum > 0
		  AND NOT attribute.attisdropped
		ORDER BY attribute.attnum`,
		database.schema, name,
	)
	if err != nil {
		return query.Table{}, fmt.Errorf("read table columns: %w", err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (query.Column, error) {
		var column query.Column
		err := row.Scan(&column.Name, &column.Type)
		return column, err
	})
	if err != nil {
		return query.Table{}, fmt.Errorf("read table columns: %w", err)
	}
	if len(columns) == 0 {
		return query.Table{}, database.notFound(ctx, tables.ErrTableNotFound, tableNamesQuery, name)
	}
	primaryKey, err := database.primaryKey(ctx, name)
	if err != nil {
		return query.Table{}, err
	}
	return query.Table{Schema: database.schema, Name: name, Columns: columns, PrimaryKey: primaryKey}, nil
}

// primaryKey reads the columns of a table's primary key, in key order; none for a view.
func (database *Database) primaryKey(ctx context.Context, name string) ([]string, error) {
	rows, err := database.pool.Query(ctx, `
		SELECT attribute.attname
		FROM pg_catalog.pg_index AS index
		JOIN pg_catalog.pg_attribute AS attribute
		  ON attribute.attrelid = index.indrelid AND attribute.attnum = ANY(index.indkey)
		WHERE index.indrelid = (quote_ident($1) || '.' || quote_ident($2))::regclass
		  AND index.indisprimary
		ORDER BY array_position(index.indkey::int2[], attribute.attnum)`,
		database.schema, name,
	)
	if err != nil {
		return nil, fmt.Errorf("read primary key: %w", err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read primary key: %w", err)
	}
	return columns, nil
}

// Run executes the statement in its own transaction, as the caller's role and with the caller's
// identity visible to row-level security policies through baseveo.user_id() and baseveo.role().
// A count runs in the same transaction, so it sees the same rows as the read.
func (database *Database) Run(ctx context.Context, caller tables.Caller, statement query.Statement) (tables.Result, error) {
	var result tables.Result
	err := callerrole.Run(ctx, database.pool, callerrole.Caller{Role: caller.Role, UserID: caller.UserID}, database.statementTimeout, func(transaction pgx.Tx) error {
		var body *string
		row := transaction.QueryRow(ctx, statement.SQL, statement.Arguments...)
		var err error
		if statement.CountsRows {
			err = row.Scan(&body, &result.Rows)
		} else {
			err = row.Scan(&body)
		}
		if err != nil {
			return err
		}
		if body != nil {
			result.Body = []byte(*body)
		}
		// Returning the error rolls the transaction back: a write that asked for one row and
		// touched several changes nothing.
		if statement.Single && result.Rows == 0 {
			return tables.ErrNoRows
		}
		if statement.Single && result.Rows > 1 {
			return tables.ErrMultipleRows
		}
		if statement.Count != nil {
			total, err := count(ctx, transaction, *statement.Count)
			if err != nil {
				return err
			}
			result.Total = &total
		}
		return nil
	})
	if err != nil {
		return tables.Result{}, database.translate(ctx, err)
	}
	return result, nil
}

// count counts the rows of a read the way the client asked.
func count(ctx context.Context, transaction pgx.Tx, request query.Count) (int64, error) {
	switch request.Mode {
	case query.CountExact:
		var total int64
		err := transaction.QueryRow(ctx, "SELECT count(*)"+request.Source, request.Arguments...).Scan(&total)
		return total, err
	case query.CountPlanned:
		return plannedCount(ctx, transaction, request)
	case query.CountEstimated:
		// Counting stops one row past the threshold: beyond it, an exact count could read the
		// whole table, and the estimate is good enough to page through it.
		limited := fmt.Sprintf("SELECT count(*) FROM (SELECT 1%s LIMIT $%d) AS limited", request.Source, len(request.Arguments)+1)
		var total int64
		if err := transaction.QueryRow(ctx, limited, append(slices.Clone(request.Arguments), request.ExactUpTo+1)...).Scan(&total); err != nil {
			return 0, err
		}
		if total <= int64(request.ExactUpTo) {
			return total, nil
		}
		return plannedCount(ctx, transaction, request)
	default:
		return 0, fmt.Errorf("unknown count mode %q", request.Mode)
	}
}

// plannedCount is the number of rows the planner expects the read to find, from the table's
// statistics and the caller's row-level security policies, without reading the rows.
func plannedCount(ctx context.Context, transaction pgx.Tx, request query.Count) (int64, error) {
	var plan string
	if err := transaction.QueryRow(ctx, "EXPLAIN (FORMAT JSON) SELECT 1"+request.Source, request.Arguments...).Scan(&plan); err != nil {
		return 0, err
	}
	var plans []struct {
		Plan struct {
			Rows float64 `json:"Plan Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan), &plans); err != nil {
		return 0, fmt.Errorf("read the query plan: %w", err)
	}
	if len(plans) == 0 {
		return 0, errors.New("read the query plan: EXPLAIN returned no plan")
	}
	return int64(plans[0].Plan.Rows), nil
}
