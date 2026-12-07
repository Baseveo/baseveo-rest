package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/baseveo/baseveo-rest/internal/suggest"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// conditionNames gives the name Postgres documents for each SQLSTATE this service reports to
// callers (PostgreSQL manual, appendix "Error Codes"). Clients match on these names.
var conditionNames = map[string]string{
	"22000": "data_exception",
	"22001": "string_data_right_truncation",
	"22003": "numeric_value_out_of_range",
	"22004": "null_value_not_allowed",
	"22007": "invalid_datetime_format",
	"22008": "datetime_field_overflow",
	"22012": "division_by_zero",
	"22021": "character_not_in_repertoire",
	"22023": "invalid_parameter_value",
	"22025": "invalid_escape_sequence",
	"2202E": "array_subscript_error",
	"22030": "duplicate_json_object_key_value",
	"22032": "invalid_json_text",
	"22P02": "invalid_text_representation",
	"22P05": "untranslatable_character",
	"23502": "not_null_violation",
	"23503": "foreign_key_violation",
	"23505": "unique_violation",
	"23514": "check_violation",
	"42501": "insufficient_privilege",
	"42883": "undefined_function",
	"428C9": "generated_always",
	"57014": "query_canceled",
	"P0001": "raise_exception",
}

// conditionName names a SQLSTATE; data exceptions without a name of their own share their class's.
func conditionName(code string) string {
	if name, known := conditionNames[code]; known {
		return name
	}
	if strings.HasPrefix(code, "22") {
		return "data_exception"
	}
	return ""
}

// translate turns Postgres errors the caller can fix into tables errors that keep everything
// Postgres says about them, and leaves every other error as an internal one.
func (database *Database) translate(ctx context.Context, err error) error {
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
		code == "428C9", // value given for a GENERATED ALWAYS column
		code == "P0001": // RAISE EXCEPTION in a function: its message is meant for the caller
		kind = tables.ErrInvalidInput
	default:
		return err
	}

	translated := &tables.DatabaseError{
		Kind:       kind,
		Message:    postgresError.Message,
		Code:       postgresError.Code,
		Reason:     conditionName(postgresError.Code),
		Detail:     postgresError.Detail,
		Hint:       postgresError.Hint,
		Table:      postgresError.TableName,
		Column:     postgresError.ColumnName,
		Constraint: postgresError.ConstraintName,
	}
	if postgresError.ConstraintName != "" && postgresError.TableName != "" {
		columns, lookupError := database.constraintColumns(ctx, postgresError.SchemaName, postgresError.TableName, postgresError.ConstraintName)
		if lookupError != nil {
			// The refusal itself is what the caller needs; the columns only help, so a failed
			// lookup is logged and the error goes out without them.
			slog.WarnContext(ctx, "constraint columns not read", "constraint", postgresError.ConstraintName, "error", lookupError)
		}
		translated.Columns = columns
	}
	return translated
}

// constraintColumnsQuery lists, in key order, the columns of a constraint or, for a unique index
// created without a constraint, of the index. Expressions in an index have no column and are left out.
const constraintColumnsQuery = `
	SELECT coalesce(
		(SELECT array_agg(attribute.attname ORDER BY keys.ordinality)
		 FROM pg_catalog.pg_constraint AS constraint_row
		 JOIN pg_catalog.pg_class AS relation ON relation.oid = constraint_row.conrelid
		 JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		 CROSS JOIN LATERAL unnest(constraint_row.conkey) WITH ORDINALITY AS keys(attnum, ordinality)
		 JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid AND attribute.attnum = keys.attnum
		 WHERE namespace.nspname = $1 AND relation.relname = $2 AND constraint_row.conname = $3),
		(SELECT array_agg(attribute.attname ORDER BY keys.ordinality)
		 FROM pg_catalog.pg_index AS index_row
		 JOIN pg_catalog.pg_class AS index_relation ON index_relation.oid = index_row.indexrelid
		 JOIN pg_catalog.pg_class AS relation ON relation.oid = index_row.indrelid
		 JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		 CROSS JOIN LATERAL unnest(index_row.indkey::int2[]) WITH ORDINALITY AS keys(attnum, ordinality)
		 JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid AND attribute.attnum = keys.attnum
		 WHERE namespace.nspname = $1 AND relation.relname = $2 AND index_relation.relname = $3),
		'{}')`

// constraintColumns runs outside the caller's transaction, which Postgres has already aborted.
// The catalog is readable by every role, so this reveals nothing the caller could not query.
func (database *Database) constraintColumns(ctx context.Context, schema, table, constraint string) ([]string, error) {
	var columns []string
	if err := database.pool.QueryRow(ctx, constraintColumnsQuery, schema, table, constraint).Scan(&columns); err != nil {
		return nil, fmt.Errorf("read constraint columns: %w", err)
	}
	return columns, nil
}

// tableNamesQuery lists the relations rest can serve from a schema, as Table looks them up.
const tableNamesQuery = `
	SELECT relation.relname
	FROM pg_catalog.pg_class AS relation
	JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
	WHERE namespace.nspname = $1 AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')`

// functionNamesQuery lists the plain, non-variadic functions of a schema.
const functionNamesQuery = `
	SELECT DISTINCT function_row.proname
	FROM pg_catalog.pg_proc AS function_row
	JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function_row.pronamespace
	WHERE namespace.nspname = $1 AND function_row.prokind = 'f' AND function_row.provariadic = 0`

// notFound reports a missing table or function with the closest existing name. Rest already
// tells a missing name (404) from a forbidden one (403), so suggesting names reveals no more.
func (database *Database) notFound(ctx context.Context, kind error, namesQuery, name string) error {
	rows, err := database.pool.Query(ctx, namesQuery, database.schema)
	if err != nil {
		return fmt.Errorf("read names for a suggestion: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read names for a suggestion: %w", err)
	}
	return &tables.NotFoundError{Kind: kind, Suggestion: suggest.Closest(name, names)}
}
