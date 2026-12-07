package query

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/baseveo/baseveo-go/suggest"
)

var comparisonOperators = map[string]string{
	"eq":  "=",
	"neq": "<>",
	"gt":  ">",
	"gte": ">=",
	"lt":  "<",
	"lte": "<=",
}

// filterOperators lists the operators in the order error messages present them.
var filterOperators = []string{"eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "is", "in"}

var orderModifiers = []string{"asc", "desc", "nullsfirst", "nullslast"}

var isKeywords = []string{"null", "true", "false", "unknown"}

var isValues = map[string]string{
	"null":    "NULL",
	"true":    "TRUE",
	"false":   "FALSE",
	"unknown": "UNKNOWN",
}

// BuildRead builds a SELECT. Without a limit, or with a larger one, at most maxRows rows are returned.
func BuildRead(table Table, parameters url.Values, maxRows int, options Options) (Statement, error) {
	statement := &builder{}

	items, err := selectItems(parameters.Get("select"))
	if err != nil {
		return Statement{}, err
	}
	current, err := (&planner{related: options.Related}).plan(table, items, parameters, "")
	if err != nil {
		return Statement{}, err
	}
	columns, err := statement.selectExpressions(current, "", table.identifier())
	if err != nil {
		return Statement{}, err
	}
	where, err := statement.readWhere(current)
	if err != nil {
		return Statement{}, err
	}
	order, err := orderBy(table, "", parameters.Get("order"))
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

	source := " FROM " + table.identifier() + where
	var count *Count
	if options.Count != CountNone {
		// Built again on its own, so that it binds only the values of the filters.
		counting := &builder{}
		countWhere, err := counting.readWhere(current)
		if err != nil {
			return Statement{}, err
		}
		count = &Count{Mode: options.Count, Source: " FROM " + table.identifier() + countWhere, Arguments: counting.arguments, ExactUpTo: maxRows}
	}
	statement.sql = fmt.Sprintf(
		"SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT %s%s%s LIMIT %s OFFSET %s) AS selected",
		columns, source, order, statement.bind(min(limit, maxRows)), statement.bind(offset),
	)
	built := statement.build()
	built.CountsRows, built.Offset, built.Count, built.Single = true, offset, count, options.Single
	return built, nil
}

// maximumRowShapes bounds how many INSERTs one request can generate.
const maximumRowShapes = 100

// BuildInsert builds an INSERT from a JSON object or array of objects. A column missing from a
// row gets its default, even when other rows set it: rows are grouped by the set of columns they
// set, and each group gets its own INSERT within one statement.
func BuildInsert(table Table, parameters url.Values, body []byte, options Options) (Statement, error) {
	selection, err := planWrite(table, parameters, options)
	if err != nil {
		return Statement{}, err
	}
	own := selection.current.parameters
	if err := rejectUnexpected(own, insertParameters, false); err != nil {
		return Statement{}, err
	}
	conflictTarget, err := upsertTarget(table, own, options)
	if err != nil {
		return Statement{}, err
	}
	returning := selection.returning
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
			insert = fmt.Sprintf("INSERT INTO %s DEFAULT VALUES%s%s", table.identifier(), onConflict(conflictTarget, options, nil), returning)
		} else {
			encodedRows, err := json.Marshal(shape.rows)
			if err != nil {
				return Statement{}, fmt.Errorf("encode rows: %w", err)
			}
			columnList := strings.Join(shape.columns, ", ")
			insert = fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM json_populate_recordset(NULL::%s, %s::json)%s%s",
				table.identifier(), columnList, columnList, table.identifier(), statement.bind(string(encodedRows)),
				onConflict(conflictTarget, options, shape.columns), returning)
		}
		inserts = append(inserts, fmt.Sprintf("%s AS (%s)", name, insert))
		selects = append(selects, "SELECT * FROM "+name)
	}

	if options.Minimal {
		statement.sql = fmt.Sprintf("WITH %s %s", strings.Join(inserts, ", "), minimalResult)
	} else {
		result, err := statement.writeResult(selection, "inserted", "("+strings.Join(selects, " UNION ALL ")+") AS inserted")
		if err != nil {
			return Statement{}, err
		}
		statement.sql = fmt.Sprintf("WITH %s %s", strings.Join(inserts, ", "), result)
	}
	return statement.forTable(options), nil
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
			return nil, &Error{
				Reason:    ReasonTooManyRowShapes,
				Message:   fmt.Sprintf("rows may use at most %d different sets of columns", maximumRowShapes),
				Parameter: BodyParameter,
			}
		}
		indexByKey[key] = len(shapes)
		shapes = append(shapes, rowShape{columns: columns, rows: []map[string]json.RawMessage{row}})
	}
	return shapes, nil
}

// BuildUpdate builds an UPDATE setting the columns of a JSON object on the rows matching the
// filters. At least one filter is required, so a forgotten filter cannot rewrite a whole table.
func BuildUpdate(table Table, parameters url.Values, body []byte, options Options) (Statement, error) {
	selection, err := planWrite(table, parameters, options)
	if err != nil {
		return Statement{}, err
	}
	rows, err := decodeRows(body)
	if err != nil {
		return Statement{}, err
	}
	if len(rows) != 1 || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return Statement{}, &Error{Reason: ReasonInvalidBody, Message: "the body must be a single JSON object", Parameter: BodyParameter}
	}
	columns, err := bodyColumns(table, rows)
	if err != nil {
		return Statement{}, err
	}
	if len(columns) == 0 {
		return Statement{}, &Error{Reason: ReasonEmptyBody, Message: "the body must set at least one column", Parameter: BodyParameter}
	}

	statement := &builder{}
	encodedRow, err := json.Marshal(rows[0])
	if err != nil {
		return Statement{}, fmt.Errorf("encode row: %w", err)
	}
	source := statement.bind(string(encodedRow))
	where, err := statement.requiredWhere(table, selection.current.parameters)
	if err != nil {
		return Statement{}, err
	}

	columnList := strings.Join(columns, ", ")
	update := fmt.Sprintf("UPDATE %s SET (%s) = (SELECT %s FROM json_populate_record(NULL::%s, %s::json))%s%s",
		table.identifier(), columnList, columnList, table.identifier(), source, where, selection.returning)
	if statement.sql, err = statement.wrapWrite("updated", update, selection); err != nil {
		return Statement{}, err
	}
	return statement.forTable(options), nil
}

// BuildDelete builds a DELETE of the rows matching the filters, which are required.
func BuildDelete(table Table, parameters url.Values, options Options) (Statement, error) {
	selection, err := planWrite(table, parameters, options)
	if err != nil {
		return Statement{}, err
	}
	statement := &builder{}
	where, err := statement.requiredWhere(table, selection.current.parameters)
	if err != nil {
		return Statement{}, err
	}
	deletion := fmt.Sprintf("DELETE FROM %s%s%s", table.identifier(), where, selection.returning)
	if statement.sql, err = statement.wrapWrite("deleted", deletion, selection); err != nil {
		return Statement{}, err
	}
	return statement.forTable(options), nil
}

// minimalResult ends a statement whose rows are not sent back: no JSON, no rows counted.
const minimalResult = "SELECT NULL::text, 0::bigint"

// wrapWrite turns a data-modifying statement into one that returns its rows as JSON, or
// nothing at all for a minimal one.
func (statement *builder) wrapWrite(name, write string, selection writeSelection) (string, error) {
	if selection.minimal {
		return fmt.Sprintf("WITH %s AS (%s) %s", name, write, minimalResult), nil
	}
	result, err := statement.writeResult(selection, name, name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("WITH %s AS (%s) %s", name, write, result), nil
}

// writeSelection is what a write sends back, once its select list is resolved.
type writeSelection struct {
	minimal bool
	// returning is the RETURNING clause: empty for a minimal write.
	returning string
	current   level
}

// planWrite resolves the select list of a write and splits its parameters between the table
// and the relations it sends back. A minimal write has no RETURNING: with one, Postgres would
// require SELECT on the columns and apply the table's read policies.
func planWrite(table Table, parameters url.Values, options Options) (writeSelection, error) {
	if options.Minimal {
		if parameters.Has("select") {
			return writeSelection{}, &Error{
				Reason: ReasonSelectWithMinimal, Parameter: "select",
				Message: "return=minimal sends no rows back: remove select, or ask for return=representation",
			}
		}
		return writeSelection{minimal: true, current: level{table: table, parameters: parameters}}, nil
	}
	items, err := selectItems(parameters.Get("select"))
	if err != nil {
		return writeSelection{}, err
	}
	for _, item := range items {
		if item.embedded && item.inner {
			return writeSelection{}, &Error{
				Reason: ReasonInnerOnWrite, Parameter: "select", Position: item.position,
				Message: "!inner filters the rows read, and a write sends back every row it changed: remove !inner",
			}
		}
	}
	current, err := (&planner{related: options.Related}).plan(table, items, parameters, "")
	if err != nil {
		return writeSelection{}, err
	}
	returned, err := returnedColumns(current)
	if err != nil {
		return writeSelection{}, err
	}
	return writeSelection{returning: " RETURNING " + returned, current: current}, nil
}

// returnedColumns lists what RETURNING must give: the columns selected, and those that link
// the rows to their relations, which the response then leaves out.
func returnedColumns(current level) (string, error) {
	if len(current.embeds) == 0 {
		columns, err := columnsOf(current.table, "", current.items)
		return strings.Join(columns, ", "), err
	}
	var names []string
	for _, item := range current.items {
		if item.embedded {
			continue
		}
		if item.name == "*" {
			return "*", nil
		}
		if _, found := current.table.column(item.name); !found {
			return "", unknownColumn(current.table, fmt.Sprintf("unknown column %q in select", item.name), "select", item.name, item.position)
		}
		names = append(names, item.name)
	}
	for _, relation := range current.embeds {
		link := relation.relation
		if link.junction != nil {
			names = append(names, link.junctionToParent.ReferencedColumns...)
		} else {
			names = append(names, link.parentColumns...)
		}
	}
	var unique []string
	for _, name := range names {
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	return quotedList(unique), nil
}

// writeResult reads the rows a write returned, from source named name, as JSON with their
// relations. Relations see the tables as they were before the statement, as every part of a
// Postgres statement does.
func (statement *builder) writeResult(selection writeSelection, name, source string) (string, error) {
	if len(selection.current.embeds) == 0 {
		return fmt.Sprintf("SELECT coalesce(json_agg(%s), '[]'::json)::text, count(*) FROM %s", name, source), nil
	}
	columns, err := statement.selectExpressions(selection.current, "", quoteIdentifier(name))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`SELECT coalesce(json_agg("written"), '[]'::json)::text, count(*) FROM (SELECT %s FROM %s) AS "written"`, columns, source), nil
}

var (
	readParameters     = []string{"select", "order", "limit", "offset"}
	mutationParameters = []string{"select"}
	insertParameters   = []string{"select", "on_conflict"}
)

type builder struct {
	sql       string
	arguments []any
	// aliases numbers the FROM aliases of relation subqueries.
	aliases int
}

// readWhere is the WHERE clause of a read: its filters and its inner relations.
func (statement *builder) readWhere(current level) (string, error) {
	conditions, err := statement.levelConditions(current, "", readParameters)
	if err != nil {
		return "", err
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), nil
}

func (statement *builder) bind(value any) string {
	statement.arguments = append(statement.arguments, value)
	return "$" + strconv.Itoa(len(statement.arguments))
}

func (statement *builder) build() Statement {
	return Statement{SQL: statement.sql, Arguments: statement.arguments}
}

// forTable builds a statement over a table, which counts the rows it returns.
func (statement *builder) forTable(options Options) Statement {
	built := statement.build()
	built.CountsRows, built.Minimal, built.Single = true, options.Minimal, options.Single
	return built
}

func (statement *builder) requiredWhere(table Table, parameters url.Values) (string, error) {
	where, err := statement.where(table, parameters, mutationParameters)
	if err != nil {
		return "", err
	}
	if where == "" {
		return "", &Error{Reason: ReasonMissingFilter, Message: "add at least one filter, for example id=eq.1"}
	}
	return where, nil
}

// where turns every parameter that is not a reserved one into a filter on the column it names.
func (statement *builder) where(table Table, parameters url.Values, reserved []string) (string, error) {
	if err := rejectUnexpected(parameters, reserved, true); err != nil {
		return "", err
	}
	conditions, err := statement.conditions(table, "", parameters, reserved)
	if err != nil {
		return "", err
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), nil
}

// conditions turns the filters among parameters into SQL conditions on the columns of table,
// qualified by qualifier (a FROM alias) unless it is empty.
func (statement *builder) conditions(table Table, qualifier string, parameters url.Values, reserved []string) ([]string, error) {
	var conditions []string
	// Sorted, so the same request always gives the same SQL and reuses the prepared statement.
	for _, name := range slices.Sorted(maps.Keys(parameters)) {
		if slices.Contains(reserved, name) {
			continue
		}
		if slices.Contains(logicalParameters, name) {
			for _, value := range parameters[name] {
				condition, err := statement.logical(table, qualifier, name, value)
				if err != nil {
					return nil, err
				}
				conditions = append(conditions, condition)
			}
			continue
		}
		column, found := table.column(name)
		if !found {
			return nil, unknownColumn(table, fmt.Sprintf("unknown column %q", name), name, name, 0)
		}
		for _, expression := range parameters[name] {
			condition, err := statement.condition(qualifier, column, expression)
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, condition)
		}
	}
	return conditions, nil
}

// columnReference names a column, qualified by a FROM alias unless qualifier is empty.
func columnReference(qualifier, name string) string {
	if qualifier == "" {
		return quoteIdentifier(name)
	}
	return qualifier + "." + quoteIdentifier(name)
}

// condition turns one filter value, such as "not.in.(1,2)", into SQL. Errors point at the
// character of the value where reading failed.
func (statement *builder) condition(qualifier string, column Column, original string) (string, error) {
	expression, negated := strings.CutPrefix(original, "not.")
	operatorPosition := positionAfter(original[:len(original)-len(expression)])
	operator, value, found := strings.Cut(expression, ".")
	if !found {
		return "", &Error{
			Reason:    ReasonMalformedFilter,
			Message:   fmt.Sprintf("filter on %q must look like operator.value, for example eq.42", column.Name),
			Parameter: column.Name,
			Position:  operatorPosition,
			Expected:  filterOperators,
		}
	}
	valuePosition := operatorPosition + utf8.RuneCountInString(operator) + 1

	name := columnReference(qualifier, column.Name)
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
			return "", &Error{
				Reason:     ReasonInvalidIsValue,
				Message:    "is accepts null, true, false or unknown",
				Parameter:  column.Name,
				Position:   valuePosition,
				Expected:   isKeywords,
				Suggestion: suggest.Closest(value, isKeywords),
			}
		}
		condition = fmt.Sprintf("%s IS %s", name, keyword)
	case "in":
		values, err := parseList(value)
		if err != nil {
			err.Parameter = column.Name
			err.Position += valuePosition - 1
			return "", err
		}
		condition = fmt.Sprintf("%s = ANY(CAST(%s::text[] AS %s[]))", name, statement.bind(values), column.Type)
	default:
		return "", &Error{
			Reason:     ReasonUnknownOperator,
			Message:    fmt.Sprintf("unknown operator %q", operator),
			Parameter:  column.Name,
			Position:   operatorPosition,
			Expected:   filterOperators,
			Suggestion: suggest.Closest(operator, filterOperators),
		}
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
			return &Error{Reason: ReasonUnexpectedParameter, Message: name + " is only accepted on GET", Parameter: name, Expected: allowed}
		}
		if !allowFilters {
			return &Error{Reason: ReasonUnexpectedParameter, Message: fmt.Sprintf("unexpected parameter %q", name), Parameter: name, Expected: allowed}
		}
	}
	return nil
}

// selectItems reads a select list; an empty one means every column.
func selectItems(value string) ([]selectItem, error) {
	if value == "" {
		return []selectItem{{name: "*"}}, nil
	}
	return parseSelect(value)
}

// orderBy parses "column[.asc|.desc][.nullsfirst|.nullslast]" items separated by commas.
func orderBy(table Table, qualifier, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	var items []string
	offset := 0
	for item := range strings.SplitSeq(value, ",") {
		trimmed := strings.TrimSpace(item)
		// partOffset is the byte offset, within value, of the part being read.
		partOffset := offset + strings.Index(item, trimmed)
		parts := strings.Split(trimmed, ".")
		column, found := table.column(parts[0])
		if !found {
			return "", unknownColumn(table, fmt.Sprintf("unknown column %q in order", parts[0]), "order", parts[0], positionAfter(value[:partOffset]))
		}
		clause := columnReference(qualifier, column.Name)
		previous := parts[0]
		for _, modifier := range parts[1:] {
			partOffset += len(previous) + 1
			previous = modifier
			switch modifier {
			case "asc", "desc":
				clause += " " + strings.ToUpper(modifier)
			case "nullsfirst":
				clause += " NULLS FIRST"
			case "nullslast":
				clause += " NULLS LAST"
			default:
				return "", &Error{
					Reason:     ReasonUnknownOrderModifier,
					Message:    fmt.Sprintf("unknown order modifier %q", modifier),
					Parameter:  "order",
					Position:   positionAfter(value[:partOffset]),
					Expected:   orderModifiers,
					Suggestion: suggest.Closest(modifier, orderModifiers),
				}
			}
		}
		items = append(items, clause)
		offset += len(item) + 1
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
		return 0, &Error{Reason: ReasonInvalidInteger, Message: name + " must be a non-negative integer", Parameter: name}
	}
	return parsed, nil
}

// parseList reads "(a,b,c)". Double quotes keep commas inside a value: ("a,b",c). Error
// positions count from the start of value; the caller sets the parameter.
func parseList(value string) ([]string, *Error) {
	inner, found := strings.CutPrefix(value, "(")
	if !found || !strings.HasSuffix(inner, ")") {
		return nil, &Error{Reason: ReasonMalformedList, Message: "in expects a list such as in.(1,2,3)", Position: 1}
	}
	inner = strings.TrimSuffix(inner, ")")
	if inner == "" {
		return []string{}, nil
	}

	var (
		values        []string
		current       strings.Builder
		quoted        bool
		quotePosition int
	)
	// Characters of value read so far: the opening parenthesis.
	read := 1
	for _, character := range inner {
		read++
		switch {
		case character == '"':
			quoted = !quoted
			if quoted {
				quotePosition = read
			}
		case character == ',' && !quoted:
			values = append(values, current.String())
			current.Reset()
		default:
			current.WriteRune(character)
		}
	}
	if quoted {
		return nil, &Error{Reason: ReasonMalformedList, Message: "unclosed quote in list", Position: quotePosition}
	}
	return append(values, current.String()), nil
}

// decodeRows accepts a JSON object or a non-empty array of objects.
func decodeRows(body []byte) ([]map[string]json.RawMessage, error) {
	const message = "the body must be a JSON object or an array of objects"
	trimmed := bytes.TrimSpace(body)
	var rows []map[string]json.RawMessage
	switch {
	case bytes.HasPrefix(trimmed, []byte("[")):
		if err := json.Unmarshal(body, &rows); err != nil {
			return nil, invalidJSON(message, body, err)
		}
	case bytes.HasPrefix(trimmed, []byte("{")):
		var row map[string]json.RawMessage
		if err := json.Unmarshal(body, &row); err != nil {
			return nil, invalidJSON(message, body, err)
		}
		rows = append(rows, row)
	default:
		return nil, &Error{Reason: ReasonInvalidBody, Message: message, Parameter: BodyParameter}
	}
	if len(rows) == 0 {
		return nil, &Error{Reason: ReasonEmptyBody, Message: "the body must contain at least one row", Parameter: BodyParameter}
	}
	return rows, nil
}

// invalidJSON points at the character where the JSON syntax broke. Other decoding errors, such
// as an array of numbers, concern a whole value and get no position.
func invalidJSON(message string, body []byte, err error) *Error {
	invalid := &Error{Reason: ReasonInvalidBody, Message: message, Parameter: BodyParameter}
	var syntaxError *json.SyntaxError
	if errors.As(err, &syntaxError) && syntaxError.Offset > 0 && int(syntaxError.Offset) <= len(body) {
		invalid.Position = utf8.RuneCount(body[:syntaxError.Offset])
	}
	return invalid
}

// bodyColumns returns the quoted, sorted union of the keys of every row, all of which must be columns.
func bodyColumns(table Table, rows []map[string]json.RawMessage) ([]string, error) {
	names := map[string]bool{}
	for _, row := range rows {
		if row == nil {
			return nil, &Error{Reason: ReasonInvalidBody, Message: "every row must be a JSON object", Parameter: BodyParameter}
		}
		// Sorted, so a body with several unknown columns always reports the same one.
		for _, name := range slices.Sorted(maps.Keys(row)) {
			if _, found := table.column(name); !found {
				return nil, unknownColumn(table, fmt.Sprintf("unknown column %q in body", name), BodyParameter, name, 0)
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
