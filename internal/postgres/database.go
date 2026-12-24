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

// Database describes the tables and functions of the schemas the handler exposes, and runs
// API statements.
type Database struct {
	pool             *pgxpool.Pool
	statementTimeout time.Duration
}

// NewDatabase returns a Database whose statements are cancelled after statementTimeout.
func NewDatabase(pool *pgxpool.Pool, statementTimeout time.Duration) *Database {
	return &Database{pool: pool, statementTimeout: statementTimeout}
}

// Table reads the columns of a table or view of the API schema from the catalog. It is read on
// every request, so schema changes apply at once. role decides which columns and, for a missing
// table, which other names may be suggested.
func (database *Database) Table(ctx context.Context, role, schema, name string) (query.Table, error) {
	rows, err := database.pool.Query(ctx, `
		SELECT attribute.attname, format_type(attribute.atttypid, attribute.atttypmod),
		       NOT has_column_privilege($3, relation.oid, attribute.attnum, 'SELECT, INSERT, UPDATE, REFERENCES'),
		       `+exactTypeSQL("attribute.atttypid")+`
		FROM pg_catalog.pg_class AS relation
		JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid
		WHERE namespace.nspname = $1
		  AND relation.relname = $2
		  AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
		  AND attribute.attnum > 0
		  AND NOT attribute.attisdropped
		ORDER BY attribute.attnum`,
		schema, name, role,
	)
	if err != nil {
		return query.Table{}, fmt.Errorf("read table columns: %w", err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (query.Column, error) {
		var column query.Column
		err := row.Scan(&column.Name, &column.Type, &column.Inaccessible, &column.ExactType)
		return column, err
	})
	if err != nil {
		return query.Table{}, fmt.Errorf("read table columns: %w", err)
	}
	if len(columns) == 0 {
		return query.Table{}, database.notFound(ctx, tables.ErrTableNotFound, tableNamesQuery, role, schema, name)
	}
	table := query.Table{Schema: schema, Name: name, Columns: columns}
	if err := database.readKeys(ctx, &table); err != nil {
		return query.Table{}, err
	}
	return table, nil
}

// keysQuery lists the primary and unique keys of a table, columns in key order. Partial and
// expression indexes are left out: they do not make a set of columns unique. The table is
// found by name in the catalog, not with a regclass cast, which needs USAGE on the schema: the
// login role the service connects as holds none, only the request roles do.
const keysQuery = `
	SELECT index.indisprimary,
	       ARRAY(SELECT attribute.attname
	             FROM unnest(index.indkey::int2[]) WITH ORDINALITY AS key(number, position)
	             JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = index.indrelid AND attribute.attnum = key.number
	             ORDER BY key.position)
	FROM pg_catalog.pg_index AS index
	WHERE index.indrelid = (
	    SELECT relation.oid
	    FROM pg_catalog.pg_class AS relation
	    JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
	    WHERE namespace.nspname = $1 AND relation.relname = $2)
	  AND index.indisunique AND index.indpred IS NULL AND index.indexprs IS NULL
	ORDER BY NOT index.indisprimary, index.indexrelid`

// foreignKeysQuery lists the foreign keys between a table and the tables of its schema, in both
// directions, columns in key order.
const foreignKeysQuery = `
	SELECT constraint_row.conname, source.relname,
	       ARRAY(SELECT attribute.attname
	             FROM unnest(constraint_row.conkey) WITH ORDINALITY AS key(number, position)
	             JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = constraint_row.conrelid AND attribute.attnum = key.number
	             ORDER BY key.position),
	       target.relname,
	       ARRAY(SELECT attribute.attname
	             FROM unnest(constraint_row.confkey) WITH ORDINALITY AS key(number, position)
	             JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = constraint_row.confrelid AND attribute.attnum = key.number
	             ORDER BY key.position)
	FROM pg_catalog.pg_constraint AS constraint_row
	JOIN pg_catalog.pg_class AS source ON source.oid = constraint_row.conrelid
	JOIN pg_catalog.pg_namespace AS source_namespace ON source_namespace.oid = source.relnamespace
	JOIN pg_catalog.pg_class AS target ON target.oid = constraint_row.confrelid
	JOIN pg_catalog.pg_namespace AS target_namespace ON target_namespace.oid = target.relnamespace
	WHERE constraint_row.contype = 'f'
	  AND source_namespace.nspname = $1 AND target_namespace.nspname = $1
	  AND (source.relname = $2 OR target.relname = $2)
	ORDER BY constraint_row.conname`

// readKeys reads the primary, unique and foreign keys of a table, for upserts and relations.
func (database *Database) readKeys(ctx context.Context, table *query.Table) error {
	rows, err := database.pool.Query(ctx, keysQuery, table.Schema, table.Name)
	if err != nil {
		return fmt.Errorf("read keys: %w", err)
	}
	type key struct {
		primary bool
		columns []string
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (key, error) {
		var found key
		err := row.Scan(&found.primary, &found.columns)
		return found, err
	})
	if err != nil {
		return fmt.Errorf("read keys: %w", err)
	}
	for _, found := range keys {
		if found.primary {
			table.PrimaryKey = found.columns
		}
		table.UniqueKeys = append(table.UniqueKeys, found.columns)
	}

	rows, err = database.pool.Query(ctx, foreignKeysQuery, table.Schema, table.Name)
	if err != nil {
		return fmt.Errorf("read foreign keys: %w", err)
	}
	table.ForeignKeys, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (query.ForeignKey, error) {
		var foreignKey query.ForeignKey
		err := row.Scan(&foreignKey.Name, &foreignKey.Table, &foreignKey.Columns, &foreignKey.ReferencedTable, &foreignKey.ReferencedColumns)
		return foreignKey, err
	})
	if err != nil {
		return fmt.Errorf("read foreign keys: %w", err)
	}
	return nil
}

// Run executes the statement in its own transaction, as the caller's role and with the caller's
// identity visible to row-level security policies through baseveo.user_id() and baseveo.role().
// The exact total of a table comes from the same statement as the page, so from the same snapshot:
// see query.Count.InRead.
func (database *Database) Run(ctx context.Context, caller tables.Caller, statement query.Statement) (tables.Result, error) {
	var result tables.Result
	err := callerrole.Run(ctx, database.pool, callerrole.Caller(caller), database.statementTimeout, func(transaction pgx.Tx) error {
		if statement.ReadOnly {
			// Turning a transaction read-only is allowed after its first queries, which set
			// the caller's role.
			if _, err := transaction.Exec(ctx, "SET LOCAL transaction_read_only = on"); err != nil {
				return fmt.Errorf("make the transaction read-only: %w", err)
			}
		}
		var body *string
		row := transaction.QueryRow(ctx, statement.SQL, statement.Arguments...)
		var counted int64
		destinations := []any{&body}
		if statement.CountsRows {
			destinations = append(destinations, &result.Rows)
		}
		if statement.Count != nil && statement.Count.InRead {
			destinations = append(destinations, &counted)
		}
		if err := row.Scan(destinations...); err != nil {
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
			total, err := count(ctx, transaction, *statement.Count, counted)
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

// count counts the rows of a read the way the client asked. counted is what the read counted
// itself, when request.InRead is set.
func count(ctx context.Context, transaction pgx.Tx, request query.Count, counted int64) (int64, error) {
	if request.InRead {
		if request.Mode == query.CountEstimated && counted > int64(request.ExactUpTo) {
			return plannedCount(ctx, transaction, request)
		}
		return counted, nil
	}
	switch request.Mode {
	case query.CountExact:
		var total int64
		err := transaction.QueryRow(ctx, "SELECT count(*)"+request.Source, request.Arguments...).Scan(&total)
		return total, err
	case query.CountPlanned:
		return plannedCount(ctx, transaction, request)
	case query.CountEstimated:
		// Counting stops one row past the threshold, as in a read that counts itself.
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
