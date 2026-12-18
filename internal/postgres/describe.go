package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/baseveo/baseveo-rest/internal/openapi"
)

// describedTablesQuery lists the tables and views of a schema with the privileges role holds on
// them. Column privileges count: a role granted SELECT on some columns may read the table.
const describedTablesQuery = `
SELECT relation.relname::text,
       coalesce(obj_description(relation.oid, 'pg_class'), ''),
       has_any_column_privilege($2, relation.oid, 'SELECT'),
       has_any_column_privilege($2, relation.oid, 'INSERT'),
       has_any_column_privilege($2, relation.oid, 'UPDATE'),
       has_table_privilege($2, relation.oid, 'DELETE'),
       ARRAY(
           SELECT attribute.attname::text
           FROM pg_catalog.pg_index AS index_row
           CROSS JOIN LATERAL unnest(index_row.indkey::int2[]) WITH ORDINALITY AS key(number, position)
           JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid AND attribute.attnum = key.number
           WHERE index_row.indrelid = relation.oid AND index_row.indisprimary
           ORDER BY key.position
       )
FROM pg_catalog.pg_class AS relation
JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
WHERE namespace.nspname = $1
  AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND has_schema_privilege($2, namespace.oid, 'USAGE')
ORDER BY relation.relname`

// describedColumnsQuery lists the columns of the tables of a schema that role holds a privilege on.
var describedColumnsQuery = `
SELECT relation.relname::text,
       attribute.attname::text,
       format_type(attribute.atttypid, attribute.atttypmod),
       ` + exactTypeSQL("attribute.atttypid") + `,
       NOT attribute.attnotnull,
       coalesce(col_description(relation.oid, attribute.attnum), ''),
       coalesce(pg_get_expr(column_default.adbin, column_default.adrelid), ''),
       column_default.adbin IS NOT NULL OR attribute.attidentity <> '' OR attribute.attgenerated <> ''
FROM pg_catalog.pg_class AS relation
JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
JOIN pg_catalog.pg_attribute AS attribute ON attribute.attrelid = relation.oid
LEFT JOIN pg_catalog.pg_attrdef AS column_default ON column_default.adrelid = relation.oid AND column_default.adnum = attribute.attnum
WHERE namespace.nspname = $1
  AND relation.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND attribute.attnum > 0
  AND NOT attribute.attisdropped
  AND has_column_privilege($2, relation.oid, attribute.attnum, 'SELECT, INSERT, UPDATE')
ORDER BY relation.relname, attribute.attnum`

// Describe reads what role may use in schema: the tables it holds a privilege on, with the
// columns it may touch, and the functions it may execute. Row-level security is not shown: it
// applies to rows, not to the schema.
func (database *Database) Describe(ctx context.Context, role, schema string) (openapi.Catalog, error) {
	catalog := openapi.Catalog{Schema: schema}
	rows, err := database.pool.Query(ctx, describedTablesQuery, schema, role)
	if err != nil {
		return openapi.Catalog{}, fmt.Errorf("describe tables: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openapi.Table, error) {
		var table openapi.Table
		err := row.Scan(&table.Name, &table.Description, &table.Select, &table.Insert, &table.Update, &table.Delete, &table.PrimaryKey)
		return table, err
	})
	if err != nil {
		return openapi.Catalog{}, fmt.Errorf("describe tables: %w", err)
	}

	rows, err = database.pool.Query(ctx, describedColumnsQuery, schema, role)
	if err != nil {
		return openapi.Catalog{}, fmt.Errorf("describe columns: %w", err)
	}
	columns := map[string][]openapi.Column{}
	var tableName string
	var column openapi.Column
	_, err = pgx.ForEachRow(rows, []any{&tableName, &column.Name, &column.Type, &column.ExactType, &column.Nullable, &column.Description, &column.Default, &column.HasDefault}, func() error {
		columns[tableName] = append(columns[tableName], column)
		return nil
	})
	if err != nil {
		return openapi.Catalog{}, fmt.Errorf("describe columns: %w", err)
	}

	for _, table := range found {
		if !table.Select && !table.Insert && !table.Update && !table.Delete {
			continue
		}
		table.Columns = columns[table.Name]
		catalog.Tables = append(catalog.Tables, table)
	}

	catalog.Functions, err = database.functionVersions(ctx, schema, nil, &role)
	if err != nil {
		return openapi.Catalog{}, err
	}
	return catalog, nil
}
