package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/baseveo/baseveo-rest/internal/query"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// functionsQuery lists the plain functions of a name in a schema. Procedures, aggregates and
// functions that only make sense inside Postgres (triggers, internal types) are left out.
const functionsQuery = `
SELECT function.proretset,
       function.prorettype = 'pg_catalog.void'::regtype::oid,
       function.provariadic <> 0,
       coalesce(function.proargnames, '{}'::text[]),
       coalesce(function.proargmodes::text[], '{}'::text[]),
       ARRAY(
           SELECT format_type(argument.type, NULL)
           FROM unnest(function.proargtypes::oid[]) WITH ORDINALITY AS argument(type, position)
           ORDER BY argument.position
       ),
       function.pronargdefaults
FROM pg_catalog.pg_proc AS function
JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function.pronamespace
WHERE namespace.nspname = $1
  AND function.proname = $2
  AND function.prokind = 'f'
  AND function.prorettype NOT IN ('pg_catalog.trigger'::regtype::oid, 'pg_catalog.event_trigger'::regtype::oid, 'pg_catalog.internal'::regtype::oid)
  AND NOT 'pg_catalog.internal'::regtype::oid = ANY(function.proargtypes::oid[])`

type functionRow struct {
	returnsSet    bool
	returnsVoid   bool
	variadic      bool
	names         []string
	modes         []string
	types         []string
	defaultsCount int16
}

// Functions reads the versions of a function of the API schema from the catalog, on every
// request like tables. Versions that cannot be called with named JSON arguments (variadic, or
// with an unnamed input) are skipped.
func (database *Database) Functions(ctx context.Context, name string) ([]query.Function, error) {
	rows, err := database.pool.Query(ctx, functionsQuery, database.schema, name)
	if err != nil {
		return nil, fmt.Errorf("read functions: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (functionRow, error) {
		var function functionRow
		err := row.Scan(&function.returnsSet, &function.returnsVoid, &function.variadic, &function.names, &function.modes, &function.types, &function.defaultsCount)
		return function, err
	})
	if err != nil {
		return nil, fmt.Errorf("read functions: %w", err)
	}

	var versions []query.Function
	for _, row := range found {
		arguments, callable := inputArguments(row)
		if !callable {
			continue
		}
		versions = append(versions, query.Function{
			Schema:      database.schema,
			Name:        name,
			Arguments:   arguments,
			ReturnsSet:  row.returnsSet,
			ReturnsVoid: row.returnsVoid,
		})
	}
	if len(versions) == 0 {
		return nil, database.notFound(ctx, tables.ErrFunctionNotFound, functionNamesQuery, name)
	}
	return versions, nil
}

// inputArguments pairs input argument names with their types. proargnames and proargmodes
// also list OUT and TABLE columns, which proargtypes leaves out; without modes, every argument
// is an input.
func inputArguments(row functionRow) ([]query.Argument, bool) {
	if row.variadic {
		return nil, false
	}
	var names []string
	if len(row.modes) == 0 {
		names = row.names
	} else {
		for index, mode := range row.modes {
			if mode == "i" || mode == "b" {
				name := ""
				if index < len(row.names) {
					name = row.names[index]
				}
				names = append(names, name)
			}
		}
	}

	arguments := make([]query.Argument, len(row.types))
	firstDefault := len(row.types) - int(row.defaultsCount)
	for index, argumentType := range row.types {
		if index >= len(names) || names[index] == "" {
			return nil, false
		}
		arguments[index] = query.Argument{Name: names[index], Type: argumentType, HasDefault: index >= firstDefault}
	}
	return arguments, true
}
