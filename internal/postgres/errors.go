package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/baseveo/baseveo-go/pgcondition"
	"github.com/baseveo/baseveo-go/suggest"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// raiseExceptionCode is the SQLSTATE of RAISE EXCEPTION without an ERRCODE.
const raiseExceptionCode = "P0001"

// readOnlyTransactionCode is the SQLSTATE of a write in a read-only transaction.
const readOnlyTransactionCode = "25006"

// chosenStatus reads the HTTP status a function chose by raising ERRCODE 'PTxyz', the
// convention PostgREST uses too. Only error statuses count: a function cannot make a failed
// statement look like a success.
func chosenStatus(code string) (int, bool) {
	digits, found := strings.CutPrefix(code, "PT")
	if !found || len(digits) != 3 {
		return 0, false
	}
	status, err := strconv.Atoi(digits)
	if err != nil || status < 400 || status > 599 || http.StatusText(status) == "" {
		return 0, false
	}
	return status, true
}

// functionReasonPattern is what a reason a function chooses may look like: the snake_case of
// every other reason, so that clients can match on it the same way.
var functionReasonPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// functionReason reads the reason a function named for its error. RAISE has no field for it, so
// the function writes DETAIL as a JSON object: {"reason": "insufficient_credit", "detail": "..."}.
// Any other DETAIL, JSON or not, is returned as it is, with no reason.
func functionReason(detail string) (reason, remainingDetail string) {
	var named struct {
		Reason *string `json:"reason"`
		Detail string  `json:"detail"`
	}
	if err := json.Unmarshal([]byte(detail), &named); err != nil || named.Reason == nil || !functionReasonPattern.MatchString(*named.Reason) {
		return "", detail
	}
	return *named.Reason, named.Detail
}

// translate turns Postgres errors the caller can fix into tables errors that keep everything
// Postgres says about them, and leaves every other error as an internal one.
func (database *Database) translate(ctx context.Context, err error) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return err
	}

	var kind error
	status, chosen := chosenStatus(postgresError.Code)
	switch code := postgresError.Code; {
	case chosen:
		kind = tables.ErrRaised
	case code == "42501":
		kind = tables.ErrPermissionDenied
	case code == "23505" || code == "23503":
		kind = tables.ErrConflict
	case code == "57014":
		kind = tables.ErrTimeout
	case code == readOnlyTransactionCode:
		kind = tables.ErrReadOnly
	case strings.HasPrefix(code, "22"), // data exception, such as a value that does not fit the column type
		code == "23502", // not null violation
		code == "23514", // check violation
		code == "42883", // operator does not exist, such as like on a type without text cast
		code == "42704", // unknown object named by the caller, such as a text search configuration or a cast type
		code == "428C9", // value given for a GENERATED ALWAYS column
		code == "21000", // cardinality violation, such as an upsert naming the same key twice
		code == "42P10", // on_conflict columns that match no unique constraint
		code == "P0001": // RAISE EXCEPTION in a function: its message is meant for the caller
		kind = tables.ErrInvalidInput
	default:
		return err
	}

	translated := &tables.DatabaseError{
		Kind:       kind,
		Message:    postgresError.Message,
		Code:       postgresError.Code,
		Reason:     pgcondition.Name(postgresError.Code),
		Detail:     postgresError.Detail,
		Hint:       postgresError.Hint,
		Table:      postgresError.TableName,
		Column:     postgresError.ColumnName,
		Constraint: postgresError.ConstraintName,
		Status:     status,
	}
	if postgresError.Code == readOnlyTransactionCode {
		// pgcondition knows only the class of this code, invalid_transaction_state.
		translated.Reason = "read_only_sql_transaction"
	}
	if chosen {
		// pgcondition has no name for PT codes: they are rest's, not Postgres's.
		translated.Reason = pgcondition.Name(raiseExceptionCode)
	}
	if chosen || postgresError.Code == raiseExceptionCode {
		if reason, detail := functionReason(postgresError.Detail); reason != "" {
			translated.Reason, translated.Detail = reason, detail
		}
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

// tableNamesQuery lists the relations rest can serve from a schema, as Table looks them up, that
// role holds a privilege on, as describedTablesQuery counts them.
const tableNamesQuery = `
	SELECT relation.relname
	FROM pg_catalog.pg_class AS relation
	JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
	WHERE namespace.nspname = $1 AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
	  AND (has_any_column_privilege($2, relation.oid, 'SELECT, INSERT, UPDATE') OR has_table_privilege($2, relation.oid, 'DELETE'))`

// functionNamesQuery lists the plain functions of a schema, except VARIADIC "any" ones, that
// role may execute.
const functionNamesQuery = `
	SELECT DISTINCT function_row.proname
	FROM pg_catalog.pg_proc AS function_row
	JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function_row.pronamespace
	WHERE namespace.nspname = $1 AND function_row.prokind = 'f' AND function_row.provariadic <> 'pg_catalog."any"'::regtype::oid
	  AND has_function_privilege($2, function_row.oid, 'EXECUTE')`

// notFound reports a missing table or function with the closest name role holds a privilege on.
// Names role cannot use are never suggested: the catalog is readable, but the API must not
// point the caller at objects hidden from them.
func (database *Database) notFound(ctx context.Context, kind error, namesQuery, role, schema, name string) error {
	rows, err := database.pool.Query(ctx, namesQuery, schema, role)
	if err != nil {
		return fmt.Errorf("read names for a suggestion: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read names for a suggestion: %w", err)
	}
	return &tables.NotFoundError{Kind: kind, Suggestion: suggest.Closest(name, names)}
}
