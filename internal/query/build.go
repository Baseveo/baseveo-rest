package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var comparisonOperators = map[string]string{
	"eq":  "=",
	"neq": "<>",
	"gt":  ">",
	"gte": ">=",
	"lt":  "<",
	"lte": "<=",
}

var isValues = map[string]string{
	"null":    "NULL",
	"true":    "TRUE",
	"false":   "FALSE",
	"unknown": "UNKNOWN",
}

// BuildRead builds a SELECT. Without a limit, or with a larger one, at most maxRows rows are returned.
func BuildRead(table Table, parameters url.Values, maxRows int) (Statement, error) {
	statement := &builder{}

	columns, err := selectList(table, parameters.Get("select"))
	if err != nil {
		return Statement{}, err
	}
	where, err := statement.where(table, parameters, readParameters)
	if err != nil {
		return Statement{}, err
	}
	order, err := orderBy(table, parameters.Get("order"))
	if err != nil {
		return Statement{}, err
	}
	limit, err := nonNegativeInteger(parameters, "limit", maxRows)
	if err != nil {
		return Statement{}, err
	}
	offset, err := nonNegativeInteger(parameters, "offset", 0)
	if err != nil {
		return Statement{}, err
	}

	statement.sql = fmt.Sprintf(
		"SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT %s FROM %s%s%s LIMIT %s OFFSET %s) AS selected",
		columns, table.identifier(), where, order, statement.bind(min(limit, maxRows)), statement.bind(offset),
	)
	return statement.build(), nil
}

// maximumRowShapes bounds how many INSERTs one request can generate.
const maximumRowShapes = 100

// BuildInsert builds an INSERT from a JSON object or array of objects. A column missing from a
// row gets its default, even when other rows set it: rows are grouped by the set of columns they
// set, and each group gets its own INSERT within one statement.
func BuildInsert(table Table, parameters url.Values, body []byte) (Statement, error) {
	if err := rejectUnexpected(parameters, mutationParameters, false); err != nil {
		return Statement{}, err
	}
	returning, err := selectList(table, parameters.Get("select"))
	if err != nil {
		return Statement{}, err
	}
	rows, err := decodeRows(body)
	if err != nil {
		return Statement{}, err
	}
	shapes, err := groupByShape(table, rows)
	if err != nil {
		return Statement{}, err
	}

	statement := &builder{}
	var inserts, selects []string
	for index, shape := range shapes {
		name := "inserted_" + strconv.Itoa(index+1)
		var insert string
		if len(shape.columns) == 0 {
			// An empty object takes every default; DEFAULT VALUES inserts a single row.
			insert = fmt.Sprintf("INSERT INTO %s DEFAULT VALUES RETURNING %s", table.identifier(), returning)
		} else {
			encodedRows, err := json.Marshal(shape.rows)
			if err != nil {
				return Statement{}, fmt.Errorf("encode rows: %w", err)
			}
			columnList := strings.Join(shape.columns, ", ")
			insert = fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM json_populate_recordset(NULL::%s, %s::json) RETURNING %s",
				table.identifier(), columnList, columnList, table.identifier(), statement.bind(string(encodedRows)), returning)
		}
		inserts = append(inserts, fmt.Sprintf("%s AS (%s)", name, insert))
		selects = append(selects, "SELECT * FROM "+name)
	}

	statement.sql = fmt.Sprintf(
		"WITH %s SELECT coalesce(json_agg(inserted), '[]'::json)::text FROM (%s) AS inserted",
		strings.Join(inserts, ", "), strings.Join(selects, " UNION ALL "),
	)
	return statement.build(), nil
}

type rowShape struct {
	columns []string
	rows    []map[string]json.RawMessage
}

// groupByShape groups rows by the set of columns they set, keeping the order shapes first appear in.
// Each empty object is its own group, since DEFAULT VALUES inserts one row at a time.
func groupByShape(table Table, rows []map[string]json.RawMessage) ([]rowShape, error) {
	var shapes []rowShape
	indexByKey := map[string]int{}
	for _, row := range rows {
		columns, err := bodyColumns(table, []map[string]json.RawMessage{row})
		if err != nil {
			return nil, err
		}
		key := strings.Join(columns, ",")
		if index, found := indexByKey[key]; found && len(columns) > 0 {
			shapes[index].rows = append(shapes[index].rows, row)
			continue
		}
		if len(shapes) == maximumRowShapes {
			return nil, fmt.Errorf("%w: rows may use at most %d different sets of columns", ErrInvalidQuery, maximumRowShapes)
		}
		indexByKey[key] = len(shapes)
		shapes = append(shapes, rowShape{columns: columns, rows: []map[string]json.RawMessage{row}})
	}
	return shapes, nil
}

// BuildUpdate builds an UPDATE setting the columns of a JSON object on the rows matching the
// filters. At least one filter is required, so a forgotten filter cannot rewrite a whole table.
func BuildUpdate(table Table, parameters url.Values, body []byte) (Statement, error) {
	returning, err := selectList(table, parameters.Get("select"))
	if err != nil {
		return Statement{}, err
	}
	rows, err := decodeRows(body)
	if err != nil {
		return Statement{}, err
	}
	if len(rows) != 1 || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return Statement{}, fmt.Errorf("%w: the body must be a single JSON object", ErrInvalidQuery)
	}
	columns, err := bodyColumns(table, rows)
	if err != nil {
		return Statement{}, err
	}
	if len(columns) == 0 {
		return Statement{}, fmt.Errorf("%w: the body must set at least one column", ErrInvalidQuery)
	}

	statement := &builder{}
	encodedRow, err := json.Marshal(rows[0])
	if err != nil {
		return Statement{}, fmt.Errorf("encode row: %w", err)
	}
	source := statement.bind(string(encodedRow))
	where, err := statement.requiredWhere(table, parameters)
	if err != nil {
		return Statement{}, err
	}

	columnList := strings.Join(columns, ", ")
	statement.sql = fmt.Sprintf(
		"WITH updated AS (UPDATE %s SET (%s) = (SELECT %s FROM json_populate_record(NULL::%s, %s::json))%s RETURNING %s) "+
			"SELECT coalesce(json_agg(updated), '[]'::json)::text FROM updated",
		table.identifier(), columnList, columnList, table.identifier(), source, where, returning,
	)
	return statement.build(), nil
}

// BuildDelete builds a DELETE of the rows matching the filters, which are required.
func BuildDelete(table Table, parameters url.Values) (Statement, error) {
	returning, err := selectList(table, parameters.Get("select"))
	if err != nil {
		return Statement{}, err
	}
	statement := &builder{}
	where, err := statement.requiredWhere(table, parameters)
	if err != nil {
		return Statement{}, err
	}
	statement.sql = fmt.Sprintf(
		"WITH deleted AS (DELETE FROM %s%s RETURNING %s) SELECT coalesce(json_agg(deleted), '[]'::json)::text FROM deleted",
		table.identifier(), where, returning,
	)
	return statement.build(), nil
}

var (
	readParameters     = []string{"select", "order", "limit", "offset"}
	mutationParameters = []string{"select"}
)

type builder struct {
	sql       string
	arguments []any
}

func (statement *builder) bind(value any) string {
	statement.arguments = append(statement.arguments, value)
	return "$" + strconv.Itoa(len(statement.arguments))
}

func (statement *builder) build() Statement {
	return Statement{SQL: statement.sql, Arguments: statement.arguments}
}

func (statement *builder) requiredWhere(table Table, parameters url.Values) (string, error) {
	where, err := statement.where(table, parameters, mutationParameters)
	if err != nil {
		return "", err
	}
	if where == "" {
		return "", fmt.Errorf("%w: add at least one filter, for example id=eq.1", ErrInvalidQuery)
	}
	return where, nil
}

// where turns every parameter that is not a reserved one into a filter on the column it names.
func (statement *builder) where(table Table, parameters url.Values, reserved []string) (string, error) {
	if err := rejectUnexpected(parameters, reserved, true); err != nil {
		return "", err
	}

	var conditions []string
	// Sorted, so the same request always gives the same SQL and reuses the prepared statement.
	for _, name := range slices.Sorted(maps.Keys(parameters)) {
		if slices.Contains(reserved, name) {
			continue
		}
		column, found := table.column(name)
		if !found {
			return "", fmt.Errorf("%w: unknown column %q", ErrInvalidQuery, name)
		}
		for _, expression := range parameters[name] {
			condition, err := statement.condition(column, expression)
			if err != nil {
				return "", err
			}
			conditions = append(conditions, condition)
		}
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), nil
}

func (statement *builder) condition(column Column, expression string) (string, error) {
	expression, negated := strings.CutPrefix(expression, "not.")
	operator, value, found := strings.Cut(expression, ".")
	if !found {
		return "", fmt.Errorf("%w: filter on %q must look like operator.value, for example eq.42", ErrInvalidQuery, column.Name)
	}

	name := quoteIdentifier(column.Name)
	var condition string
	switch operator {
	case "eq", "neq", "gt", "gte", "lt", "lte":
		// The value is sent as text and cast to the column type, so Postgres parses it the way
		// it parses any literal of that type, and rejects it if it does not fit.
		condition = fmt.Sprintf("%s %s CAST(%s::text AS %s)", name, comparisonOperators[operator], statement.bind(value), column.Type)
	case "like", "ilike":
		condition = fmt.Sprintf("%s::text %s %s::text", name, strings.ToUpper(operator), statement.bind(strings.ReplaceAll(value, "*", "%")))
	case "is":
		keyword, known := isValues[value]
		if !known {
			return "", fmt.Errorf("%w: is accepts null, true, false or unknown", ErrInvalidQuery)
		}
		condition = fmt.Sprintf("%s IS %s", name, keyword)
	case "in":
		values, err := parseList(value)
		if err != nil {
			return "", err
		}
		condition = fmt.Sprintf("%s = ANY(CAST(%s::text[] AS %s[]))", name, statement.bind(values), column.Type)
	default:
		return "", fmt.Errorf("%w: unknown operator %q", ErrInvalidQuery, operator)
	}

	if negated {
		condition = "NOT (" + condition + ")"
	}
	return condition, nil
}

func rejectUnexpected(parameters url.Values, allowed []string, allowFilters bool) error {
	for name := range parameters {
		if slices.Contains(allowed, name) {
			continue
		}
		if slices.Contains(readParameters, name) {
			return fmt.Errorf("%w: %s is only accepted on GET", ErrInvalidQuery, name)
		}
		if !allowFilters {
			return fmt.Errorf("%w: unexpected parameter %q", ErrInvalidQuery, name)
		}
	}
	return nil
}

func selectList(table Table, value string) (string, error) {
	if value == "" || value == "*" {
		return "*", nil
	}
	var columns []string
	for name := range strings.SplitSeq(value, ",") {
		column, found := table.column(strings.TrimSpace(name))
		if !found {
			return "", fmt.Errorf("%w: unknown column %q in select", ErrInvalidQuery, strings.TrimSpace(name))
		}
		columns = append(columns, quoteIdentifier(column.Name))
	}
	return strings.Join(columns, ", "), nil
}

// orderBy parses "column[.asc|.desc][.nullsfirst|.nullslast]" items separated by commas.
func orderBy(table Table, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		parts := strings.Split(strings.TrimSpace(item), ".")
		column, found := table.column(parts[0])
		if !found {
			return "", fmt.Errorf("%w: unknown column %q in order", ErrInvalidQuery, parts[0])
		}
		clause := quoteIdentifier(column.Name)
		for _, modifier := range parts[1:] {
			switch modifier {
			case "asc", "desc":
				clause += " " + strings.ToUpper(modifier)
			case "nullsfirst":
				clause += " NULLS FIRST"
			case "nullslast":
				clause += " NULLS LAST"
			default:
				return "", fmt.Errorf("%w: unknown order modifier %q", ErrInvalidQuery, modifier)
			}
		}
		items = append(items, clause)
	}
	return " ORDER BY " + strings.Join(items, ", "), nil
}

func nonNegativeInteger(parameters url.Values, name string, fallback int) (int, error) {
	value := parameters.Get(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("%w: %s must be a non-negative integer", ErrInvalidQuery, name)
	}
	return parsed, nil
}

// parseList reads "(a,b,c)". Double quotes keep commas inside a value: ("a,b",c).
func parseList(value string) ([]string, error) {
	inner, found := strings.CutPrefix(value, "(")
	if !found || !strings.HasSuffix(inner, ")") {
		return nil, fmt.Errorf("%w: in expects a list such as in.(1,2,3)", ErrInvalidQuery)
	}
	inner = strings.TrimSuffix(inner, ")")
	if inner == "" {
		return []string{}, nil
	}

	var (
		values  []string
		current strings.Builder
		quoted  bool
	)
	for _, character := range inner {
		switch {
		case character == '"':
			quoted = !quoted
		case character == ',' && !quoted:
			values = append(values, current.String())
			current.Reset()
		default:
			current.WriteRune(character)
		}
	}
	if quoted {
		return nil, fmt.Errorf("%w: unclosed quote in list", ErrInvalidQuery)
	}
	return append(values, current.String()), nil
}

// decodeRows accepts a JSON object or a non-empty array of objects.
func decodeRows(body []byte) ([]map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	var rows []map[string]json.RawMessage
	switch {
	case bytes.HasPrefix(trimmed, []byte("[")):
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, fmt.Errorf("%w: the body must be a JSON object or an array of objects", ErrInvalidQuery)
		}
	case bytes.HasPrefix(trimmed, []byte("{")):
		var row map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &row); err != nil {
			return nil, fmt.Errorf("%w: the body must be a JSON object or an array of objects", ErrInvalidQuery)
		}
		rows = append(rows, row)
	default:
		return nil, fmt.Errorf("%w: the body must be a JSON object or an array of objects", ErrInvalidQuery)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: the body must contain at least one row", ErrInvalidQuery)
	}
	return rows, nil
}

// bodyColumns returns the quoted, sorted union of the keys of every row, all of which must be columns.
func bodyColumns(table Table, rows []map[string]json.RawMessage) ([]string, error) {
	names := map[string]bool{}
	for _, row := range rows {
		if row == nil {
			return nil, fmt.Errorf("%w: every row must be a JSON object", ErrInvalidQuery)
		}
		for name := range row {
			if _, found := table.column(name); !found {
				return nil, fmt.Errorf("%w: unknown column %q in body", ErrInvalidQuery, name)
			}
			names[name] = true
		}
	}
	var columns []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		columns = append(columns, quoteIdentifier(name))
	}
	return columns, nil
}
