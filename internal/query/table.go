// Package query turns REST requests into parameterised SQL statements. Identifiers come only
// from the table's catalog description and values are always bound as parameters, so no part of
// the request is ever spliced into SQL text.
package query

import (
	"errors"
	"strings"
)

// ErrInvalidQuery is returned when the request parameters or body cannot be turned into SQL.
var ErrInvalidQuery = errors.New("invalid query")

// Column is a column as described by the Postgres catalog.
type Column struct {
	Name string
	// Type is the SQL type as format_type prints it, for example "integer" or "character varying(80)".
	Type string
	// ExactType is set for a column of exact numbers, read through domains: numeric or bigint, or
	// numeric[] or bigint[] for their arrays. The response writes their values as JSON strings,
	// which JavaScript cannot round as it rounds numbers. Empty for every other type.
	ExactType string
	// Inaccessible marks a column the caller holds no privilege on. It stays known, so that
	// Postgres refuses its use with a permission error, but it is never suggested for a
	// mistyped name: that would tell the caller about columns hidden from them.
	Inaccessible bool
}

// Table is a table or view as described by the Postgres catalog.
type Table struct {
	Schema  string
	Name    string
	Columns []Column
	// PrimaryKey lists the columns of the primary key, in key order; empty for a view or a
	// table without one.
	PrimaryKey []string
	// UniqueKeys lists the column sets of the primary key and of every unique constraint.
	UniqueKeys [][]string
	// ForeignKeys lists the foreign keys between this table and the tables of its schema, in
	// both directions: those of the table, and those of other tables that reference it.
	ForeignKeys []ForeignKey
	// from, set for the rows a function returns, writes the call that produces them.
	from func(statement *builder) string
}

// ForeignKey is a foreign key constraint: Columns of Table reference ReferencedColumns of
// ReferencedTable, in the same order.
type ForeignKey struct {
	Name              string
	Table             string
	Columns           []string
	ReferencedTable   string
	ReferencedColumns []string
}

// Statement is SQL text with its bound arguments. It returns one row: the JSON result as text,
// then, when CountsRows is set, the number of rows the result holds, then, when Count.InRead is
// set, the number of rows that pass the filters.
type Statement struct {
	SQL       string
	Arguments []any
	// CountsRows is set on statements over a table, whose second column is the number of rows.
	CountsRows bool
	// Minimal statements return no rows: their result is NULL.
	Minimal bool
	// Offset is the first row of a read, for the Content-Range of the response.
	Offset int
	// Count, when set, counts the rows that pass the read's filters.
	Count *Count
	// Single statements must return exactly one row, or be rolled back.
	Single bool
	// ReadOnly statements run in a read-only transaction: calls made by GET.
	ReadOnly bool
}

func (table Table) column(name string) (Column, bool) {
	for _, column := range table.Columns {
		if column.Name == name {
			return column, true
		}
	}
	return Column{}, false
}

// fromClause is what a read names in FROM: the table, or the call that produces the rows of a
// function result, its arguments bound into statement.
func (table Table) fromClause(statement *builder) string {
	if table.from == nil {
		return table.identifier()
	}
	return table.from(statement) + " AS " + table.identifier()
}

// identifier names the table in SQL; the rows of a function call go by the function's name.
func (table Table) identifier() string {
	if table.from != nil {
		return quoteIdentifier(table.Name)
	}
	return quoteIdentifier(table.Schema) + "." + quoteIdentifier(table.Name)
}

// quoteIdentifier is only ever given names read from the catalog, quoted so that names with
// capitals or spaces keep working.
func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
