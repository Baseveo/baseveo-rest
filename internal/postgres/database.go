// Package postgres implements tables.Database: it reads table descriptions from the catalog
// and runs statements as the caller's role.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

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
		return query.Table{}, tables.ErrTableNotFound
	}
	return query.Table{Schema: database.schema, Name: name, Columns: columns}, nil
}

// Run executes the statement in its own transaction, as the caller's role and with the caller's
// identity visible to row-level security policies through baseveo.user_id() and baseveo.role().
func (database *Database) Run(ctx context.Context, caller tables.Caller, statement query.Statement) ([]byte, error) {
	var result string
	err := pgx.BeginFunc(ctx, database.pool, func(transaction pgx.Tx) error {
		// The role is one of three fixed names checked by the handler; SET ROLE takes no parameter.
		if _, err := transaction.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{caller.Role}.Sanitize()); err != nil {
			return fmt.Errorf("switch role: %w", err)
		}
		if _, err := transaction.Exec(ctx,
			"SELECT set_config('request.role', $1, true), set_config('request.user_id', $2, true), set_config('statement_timeout', $3, true)",
			caller.Role, caller.UserID, postgresDuration(database.statementTimeout),
		); err != nil {
			return fmt.Errorf("set request settings: %w", err)
		}
		return transaction.QueryRow(ctx, statement.SQL, statement.Arguments...).Scan(&result)
	})
	if err != nil {
		return nil, translate(err)
	}
	return []byte(result), nil
}

// postgresDuration formats a duration the way statement_timeout reads it.
func postgresDuration(duration time.Duration) string {
	return fmt.Sprintf("%dms", duration.Milliseconds())
}

// translate turns Postgres errors the caller can fix into tables errors that keep Postgres's
// message, and leaves every other error as an internal one.
func translate(err error) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return err
	}

	var kind error
	switch code := postgresError.Code; {
	case code == "42501":
		kind = tables.ErrPermissionDenied
	case code == "23505" || code == "23503":
		kind = tables.ErrConflict
	case code == "57014":
		kind = tables.ErrTimeout
	case strings.HasPrefix(code, "22"), // data exception, such as a value that does not fit the column type
		code == "23502", // not null violation
		code == "23514", // check violation
		code == "42883", // operator does not exist, such as like on a type without text cast
		code == "428C9": // value given for a GENERATED ALWAYS column
		kind = tables.ErrInvalidInput
	default:
		return err
	}
	return &tables.DatabaseError{Kind: kind, Message: postgresError.Message}
}
