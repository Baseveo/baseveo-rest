// Package openapi describes the API of an exposed schema as an OpenAPI 3.1 document, showing
// only the tables and functions the caller's role may use.
package openapi

import (
	"slices"
	"strings"

	"github.com/baseveo/baseveo-rest/internal/query"
)

// MediaType is the type of the document.
const MediaType = "application/openapi+json"

// Catalog is what a role may use in a schema.
type Catalog struct {
	Schema    string
	Tables    []Table
	Functions []query.Function
}

// Table is a table or view, with the privileges the role holds on it.
type Table struct {
	Name        string
	Description string
	Columns     []Column
	PrimaryKey  []string
	Select      bool
	Insert      bool
	Update      bool
	Delete      bool
}

// Column is a column the role holds a privilege on.
type Column struct {
	Name string
	// Type is the SQL type as format_type prints it.
	Type string
	// ExactType is set for exact numbers, written as JSON strings: see query.Column.ExactType.
	ExactType   string
	Nullable    bool
	Description string
	// Default is the SQL expression of the default, if any. HasDefault is also set for an
	// identity or generated column, which have none.
	Default    string
	HasDefault bool
}

// object is a JSON object; maps are written with sorted keys, so documents are stable.
type object = map[string]any

// Document builds the OpenAPI document of catalog.
func Document(catalog Catalog) map[string]any {
	paths := object{}
	schemas := object{}
	for _, table := range catalog.Tables {
		schemas[table.Name] = rowSchema(table)
		paths["/"+table.Name] = tablePath(table)
	}
	for _, name := range functionNames(catalog.Functions) {
		paths["/rpc/"+name] = functionPath(name, catalog.Functions)
	}
	return object{
		"openapi": "3.1.0",
		"info": object{
			"title":       "Baseveo REST API",
			"version":     "v1",
			"description": "Tables, views and functions of the schema " + catalog.Schema + " that the caller's role may use.",
		},
		"servers":  []object{{"url": "/rest/v1"}},
		"security": []object{{"apikey": []string{}}, {"apikey": []string{}, "bearer": []string{}}},
		"paths":    paths,
		"components": object{
			"schemas":    schemas,
			"parameters": readParameters(),
			"securitySchemes": object{
				"apikey": object{"type": "apiKey", "in": "header", "name": "apikey"},
				"bearer": object{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"},
			},
		},
	}
}

// rowSchema describes a row. Required properties are those an insert must give: NOT NULL
// columns without a default.
func rowSchema(table Table) object {
	properties := object{}
	required := []string{}
	for _, column := range table.Columns {
		property := valueSchema(column.Type, column.ExactType)
		if column.Nullable {
			property = object{"anyOf": []object{property, {"type": "null"}}}
		}
		var notes []string
		if column.Description != "" {
			notes = append(notes, column.Description)
		}
		if slices.Contains(table.PrimaryKey, column.Name) {
			notes = append(notes, "Primary key.")
		}
		if column.Default != "" {
			notes = append(notes, "Default: "+column.Default+".")
		}
		notes = append(notes, "SQL type: "+column.Type+".")
		property["description"] = strings.Join(notes, " ")
		properties[column.Name] = property
		if !column.Nullable && !column.HasDefault {
			required = append(required, column.Name)
		}
	}
	schema := object{"type": "object", "properties": properties, "required": required}
	if table.Description != "" {
		schema["description"] = table.Description
	}
	return schema
}

// valueSchema is typeSchema for a value whose exact number type, through domains, the catalog
// gives as exactType: a domain over numeric is written as a string too.
func valueSchema(sqlType, exactType string) object {
	if exactType != "" {
		return typeSchema(exactType)
	}
	return typeSchema(sqlType)
}

// typeSchema maps a SQL type to the JSON Schema of its JSON value as the service writes it:
// as Postgres's to_json does, except for exact numbers, written as strings so that no client
// reads them as floating point numbers.
func typeSchema(sqlType string) object {
	if element, isArray := strings.CutSuffix(sqlType, "[]"); isArray {
		return object{"type": "array", "items": typeSchema(element)}
	}
	base, _, _ := strings.Cut(sqlType, "(")
	switch strings.TrimSpace(base) {
	case "smallint", "integer":
		return object{"type": "integer"}
	case "bigint":
		return object{"type": "string", "pattern": "^-?[0-9]+$"}
	case "numeric":
		return object{"type": "string", "format": "decimal"}
	case "real", "double precision":
		return object{"type": "number"}
	case "boolean":
		return object{"type": "boolean"}
	case "json", "jsonb":
		return object{}
	case "uuid":
		return object{"type": "string", "format": "uuid"}
	case "date":
		return object{"type": "string", "format": "date"}
	case "timestamp with time zone", "timestamp without time zone":
		return object{"type": "string", "format": "date-time"}
	}
	return object{"type": "string"}
}

func reference(kind, name string) object {
	return object{"$ref": "#/components/" + kind + "/" + jsonPointerEscape(name)}
}

// jsonPointerEscape escapes a name for a JSON pointer: ~ and / have a meaning there.
func jsonPointerEscape(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// readParameters are the query parameters every read accepts.
func readParameters() object {
	return object{
		"select": object{"name": "select", "in": "query", "schema": object{"type": "string"},
			"description": "Columns, aliases, JSON paths, casts and embedded relations: id,title,author:users(name)."},
		"order": object{"name": "order", "in": "query", "schema": object{"type": "string"},
			"description": "Sort order: created_at.desc,id."},
		"limit":  object{"name": "limit", "in": "query", "schema": object{"type": "integer", "minimum": 0}},
		"offset": object{"name": "offset", "in": "query", "schema": object{"type": "integer", "minimum": 0}},
		"or": object{"name": "or", "in": "query", "schema": object{"type": "string"},
			"description": "Filters joined by OR: (done.is.true,priority.gt.2)."},
		"prefer": object{"name": "Prefer", "in": "header", "schema": object{"type": "string"},
			"description": "count=exact|planned|estimated on reads; return=minimal|representation on writes."},
	}
}

// filterParameters are a filter per column: column=operator.value.
func filterParameters(table Table) []object {
	parameters := []object{}
	for _, column := range table.Columns {
		parameters = append(parameters, object{
			"name": column.Name, "in": "query", "schema": object{"type": "string"},
			"description": "Filter: operator.value, such as eq.42 or in.(1,2).",
		})
	}
	return parameters
}

func rowsResponse(rows object) object {
	return object{"description": "The rows.", "content": object{"application/json": object{"schema": object{"type": "array", "items": rows}}}}
}

func tablePath(table Table) object {
	row := reference("schemas", table.Name)
	filters := filterParameters(table)
	shared := []object{reference("parameters", "select"), reference("parameters", "prefer")}
	path := object{}
	if table.Select {
		path["get"] = object{
			"summary": "Read rows of " + table.Name,
			"parameters": slices.Concat(shared, []object{
				reference("parameters", "order"), reference("parameters", "limit"), reference("parameters", "offset"), reference("parameters", "or"),
			}, filters),
			"responses": object{"200": rowsResponse(row)},
		}
	}
	body := object{"required": true, "content": object{"application/json": object{"schema": object{
		"oneOf": []object{row, {"type": "array", "items": row}},
	}}}}
	if table.Insert {
		path["post"] = object{
			"summary": "Insert rows into " + table.Name, "parameters": shared, "requestBody": body,
			"responses": object{"201": rowsResponse(row)},
		}
	}
	if table.Update {
		// An update gives only the columns it changes: the row without required columns.
		partial := object{"required": true, "content": object{"application/json": object{"schema": object{
			"type": "object", "properties": rowSchema(table)["properties"],
		}}}}
		path["patch"] = object{
			"summary": "Update the rows of " + table.Name + " that pass the filters", "parameters": slices.Concat(shared, filters),
			"requestBody": partial, "responses": object{"200": rowsResponse(row), "204": object{"description": "Updated, with return=minimal."}},
		}
	}
	if table.Delete {
		path["delete"] = object{
			"summary": "Delete the rows of " + table.Name + " that pass the filters", "parameters": slices.Concat(shared, filters),
			"responses": object{"200": rowsResponse(row), "204": object{"description": "Deleted, with return=minimal."}},
		}
	}
	return path
}

func functionNames(functions []query.Function) []string {
	var names []string
	for _, function := range functions {
		names = append(names, function.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// functionPath describes POST and GET calls of every version of a function the role may execute.
func functionPath(name string, functions []query.Function) object {
	var bodies []object
	var result object
	for _, function := range functions {
		if function.Name != name {
			continue
		}
		bodies = append(bodies, argumentsSchema(function))
		result = resultSchema(function)
	}
	body := bodies[0]
	if len(bodies) > 1 {
		body = object{"oneOf": bodies}
	}
	response := object{"200": object{"description": "The result of the function.", "content": object{"application/json": object{"schema": result}}}}
	return object{
		"post": object{
			"summary":     "Call " + name,
			"requestBody": object{"content": object{"application/json": object{"schema": body}}},
			"responses":   response,
		},
		"get": object{
			"summary":     "Call " + name + " in a read-only transaction, arguments in the query string",
			"description": "A function that writes answers 405: call it with POST.",
			"responses":   response,
		},
	}
}

func argumentsSchema(function query.Function) object {
	if function.Unnamed {
		return typeSchema(function.Arguments[0].Type)
	}
	properties := object{}
	required := []string{}
	for index, argument := range function.Arguments {
		property := typeSchema(argument.Type)
		if function.Variadic && index == len(function.Arguments)-1 {
			property["description"] = "VARIADIC: a JSON array, or the parameter repeated in a GET."
		}
		properties[argument.Name] = property
		if !argument.HasDefault {
			required = append(required, argument.Name)
		}
	}
	return object{"type": "object", "properties": properties, "required": required}
}

func resultSchema(function query.Function) object {
	if function.ReturnsVoid {
		return object{"type": "null"}
	}
	if len(function.Columns) == 0 {
		if function.ExactType == "" && function.ReturnsSet {
			return object{"type": "array"}
		}
		if function.ExactType == "" {
			return object{}
		}
		if function.ReturnsSet {
			return object{"type": "array", "items": typeSchema(function.ExactType)}
		}
		return typeSchema(function.ExactType)
	}
	properties := object{}
	for _, column := range function.Columns {
		properties[column.Name] = valueSchema(column.Type, column.ExactType)
	}
	row := object{"type": "object", "properties": properties}
	if function.ReturnsSet {
		return object{"type": "array", "items": row}
	}
	return row
}
