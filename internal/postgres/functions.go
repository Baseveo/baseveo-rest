package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/baseveo/baseveo-rest/internal/query"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// functionsQuery lists the plain functions of a name in a schema. Procedures, aggregates,
// functions that only make sense inside Postgres (triggers, internal types) and VARIADIC "any",
// which no JSON value can fill, are left out. Alongside the input types, it reads the types of
// every argument, OUT and TABLE columns included, and the attributes of a composite return
// type: the columns of the rows the function returns. Without $2 it lists every function of the
// schema; with $3 only those that role may execute.
var functionsQuery = `
SELECT function.proname::text,
       function.proretset,
       function.prorettype = 'pg_catalog.void'::regtype::oid,
       function.prorettype = 'pg_catalog.record'::regtype::oid,
       function.provariadic <> 0,
       coalesce(function.proargnames, '{}'::text[]),
       coalesce(function.proargmodes::text[], '{}'::text[]),
       ARRAY(
           SELECT format_type(argument.type, NULL)
           FROM unnest(function.proargtypes::oid[]) WITH ORDINALITY AS argument(type, position)
           ORDER BY argument.position
       ),
       ARRAY(
           SELECT format_type(argument.type, NULL)
           FROM unnest(coalesce(function.proallargtypes, function.proargtypes::oid[])) WITH ORDINALITY AS argument(type, position)
           ORDER BY argument.position
       ),
       ARRAY(
           SELECT ` + exactTypeSQL("argument.type") + `
           FROM unnest(coalesce(function.proallargtypes, function.proargtypes::oid[])) WITH ORDINALITY AS argument(type, position)
           ORDER BY argument.position
       ),
       ARRAY(
           SELECT attribute.attname::text
           FROM pg_catalog.pg_attribute AS attribute
           WHERE attribute.attrelid = return_type.typrelid AND attribute.attnum > 0 AND NOT attribute.attisdropped
           ORDER BY attribute.attnum
       ),
       ARRAY(
           SELECT format_type(attribute.atttypid, attribute.atttypmod)
           FROM pg_catalog.pg_attribute AS attribute
           WHERE attribute.attrelid = return_type.typrelid AND attribute.attnum > 0 AND NOT attribute.attisdropped
           ORDER BY attribute.attnum
       ),
       ARRAY(
           SELECT ` + exactTypeSQL("attribute.atttypid") + `
           FROM pg_catalog.pg_attribute AS attribute
           WHERE attribute.attrelid = return_type.typrelid AND attribute.attnum > 0 AND NOT attribute.attisdropped
           ORDER BY attribute.attnum
       ),
       ` + exactTypeSQL("function.prorettype") + `,
       function.pronargdefaults
FROM pg_catalog.pg_proc AS function
JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = function.pronamespace
JOIN pg_catalog.pg_type AS return_type ON return_type.oid = function.prorettype
WHERE namespace.nspname = $1
  AND ($2::text IS NULL OR function.proname = $2)
  AND ($3::text IS NULL OR (has_function_privilege($3, function.oid, 'EXECUTE') AND has_schema_privilege($3, namespace.oid, 'USAGE')))
  AND function.prokind = 'f'
  AND function.provariadic <> 'pg_catalog."any"'::regtype::oid
  AND function.prorettype NOT IN ('pg_catalog.trigger'::regtype::oid, 'pg_catalog.event_trigger'::regtype::oid, 'pg_catalog.internal'::regtype::oid)
  AND NOT 'pg_catalog.internal'::regtype::oid = ANY(function.proargtypes::oid[])`

type functionRow struct {
	name          string
	returnsSet    bool
	returnsVoid   bool
	returnsRecord bool
	variadic      bool
	names         []string
	modes         []string
	// types are those of the input arguments; allTypes those of every argument, in the order
	// of names and modes.
	types          []string
	allTypes       []string
	attributes     []string
	attributeTypes []string
	// allExactTypes and attributeExactTypes give the query.Column.ExactType of allTypes and
	// attributeTypes; exactType that of the value returned, for a function returning one.
	allExactTypes       []string
	attributeExactTypes []string
	exactType           string
	defaultsCount       int16
}

// Functions reads the versions of a function of the API schema from the catalog, on every
// request like tables. Versions with an unnamed input are skipped, except a single one of a
// type that takes the request body (query.UnnamedTypes).
func (database *Database) Functions(ctx context.Context, role, schema, name string) ([]query.Function, error) {
	versions, err := database.functionVersions(ctx, schema, &name, nil)
	if err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, database.notFound(ctx, tables.ErrFunctionNotFound, functionNamesQuery, role, schema, name)
	}
	return versions, nil
}

// functionVersions reads the callable versions of the function name, or of every function when
// name is nil, keeping only those role may execute when role is not nil.
func (database *Database) functionVersions(ctx context.Context, schema string, name, role *string) ([]query.Function, error) {
	rows, err := database.pool.Query(ctx, functionsQuery, schema, name, role)
	if err != nil {
		return nil, fmt.Errorf("read functions: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (functionRow, error) {
		var function functionRow
		err := row.Scan(&function.name, &function.returnsSet, &function.returnsVoid, &function.returnsRecord, &function.variadic, &function.names, &function.modes,
			&function.types, &function.allTypes, &function.allExactTypes, &function.attributes, &function.attributeTypes,
			&function.attributeExactTypes, &function.exactType, &function.defaultsCount)
		return function, err
	})
	if err != nil {
		return nil, fmt.Errorf("read functions: %w", err)
	}

	var versions []query.Function
	for _, row := range found {
		arguments, unnamed, callable := inputArguments(row)
		if !callable {
			continue
		}
		versions = append(versions, query.Function{
			Schema:      schema,
			Name:        row.name,
			Arguments:   arguments,
			ReturnsSet:  row.returnsSet,
			ReturnsVoid: row.returnsVoid,
			ExactType:   row.exactType,
			Columns:     resultColumns(row),
			Variadic:    row.variadic,
			Unnamed:     unnamed,
		})
	}
	return versions, nil
}

// inputArguments pairs input argument names with their types. proargnames and proargmodes
// also list OUT and TABLE columns, which proargtypes leaves out; without modes, every argument
// is an input, and a VARIADIC one has mode "v". A function is callable when every input has a
// name, or when its only input is unnamed and of a type that takes the request body.
func inputArguments(row functionRow) (arguments []query.Argument, unnamed, callable bool) {
	var names []string
	if len(row.modes) == 0 {
		names = row.names
	} else {
		for index, mode := range row.modes {
			if mode == "i" || mode == "b" || mode == "v" {
				name := ""
				if index < len(row.names) {
					name = row.names[index]
				}
				names = append(names, name)
			}
		}
	}

	if len(row.types) == 1 && (len(names) == 0 || names[0] == "") && !row.variadic {
		if !slices.Contains(query.UnnamedTypes, row.types[0]) {
			return nil, false, false
		}
		return []query.Argument{{Type: row.types[0]}}, true, true
	}
	arguments = make([]query.Argument, len(row.types))
	firstDefault := len(row.types) - int(row.defaultsCount)
	for index, argumentType := range row.types {
		if index >= len(names) || names[index] == "" {
			return nil, false, false
		}
		arguments[index] = query.Argument{Name: names[index], Type: argumentType, HasDefault: index >= firstDefault}
	}
	return arguments, false, true
}

// resultColumns lists the columns of the rows a function returns: the attributes of a table
// or composite type, or the OUT and TABLE columns of a function returning record. A function
// returning a single base value, or a record without declared columns, has none.
func resultColumns(row functionRow) []query.Column {
	var columns []query.Column
	if row.returnsRecord {
		for index, mode := range row.modes {
			if (mode == "o" || mode == "b" || mode == "t") && index < len(row.names) && index < len(row.allTypes) {
				columns = append(columns, query.Column{Name: row.names[index], Type: row.allTypes[index], ExactType: row.allExactTypes[index]})
			}
		}
		return columns
	}
	for index, name := range row.attributes {
		columns = append(columns, query.Column{Name: name, Type: row.attributeTypes[index], ExactType: row.attributeExactTypes[index]})
	}
	return columns
}
