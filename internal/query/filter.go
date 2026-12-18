package query

import (
	"errors"
	"fmt"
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

// containmentOperators compare arrays, ranges and jsonb values.
var containmentOperators = map[string]string{
	"cs":  "@>",
	"cd":  "<@",
	"ov":  "&&",
	"sl":  "<<",
	"sr":  ">>",
	"nxl": "&<",
	"nxr": "&>",
	"adj": "-|-",
}

// textOperators compare the column read as text with a pattern.
var textOperators = map[string]string{
	"like":   "LIKE",
	"ilike":  "ILIKE",
	"match":  "~",
	"imatch": "~*",
}

// searchFunctions turn the value of a full-text operator into a tsquery.
var searchFunctions = map[string]string{
	"fts":   "to_tsquery",
	"plfts": "plainto_tsquery",
	"phfts": "phraseto_tsquery",
	"wfts":  "websearch_to_tsquery",
}

// filterOperators lists the operators in the order error messages present them.
var filterOperators = []string{
	"eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in",
	"cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts",
}

// quantifiedOperators accept (any) or (all) before a list: name=like(any).{a*,b*}.
var quantifiedOperators = []string{"eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch"}

var isKeywords = []string{"null", "true", "false", "unknown"}

var isValues = map[string]string{
	"null":    "NULL",
	"true":    "TRUE",
	"false":   "FALSE",
	"unknown": "UNKNOWN",
}

// target is what a filter, an order or a select item reads: a column, or a JSON path in one.
type target struct {
	// name is how the request wrote it, for messages: "data->>age".
	name string
	// sql reads the value; type is its SQL type.
	sql     string
	sqlType string
	// last is the last key of a JSON path, or the column name: the default output name.
	last string
	// exactType is the column's Column.ExactType when the target is the whole column.
	exactType string
}

// resolveTarget reads a column name, possibly followed by a JSON path such as data->tags->0
// or data->>name, and checks the column against table. parameter is the request parameter it
// came from, for errors. Path keys are written as SQL literals, so that select and order,
// which bind nothing, read paths the same way as filters.
func resolveTarget(table Table, qualifier, name, parameter string) (target, error) {
	if column, found := table.column(name); found {
		return target{name: name, sql: columnReference(qualifier, name), sqlType: column.Type, last: name, exactType: column.ExactType}, nil
	}
	columnName, path, hasPath := strings.Cut(name, "->")
	column, found := table.column(columnName)
	if !hasPath || !found {
		return target{}, unknownColumn(table, fmt.Sprintf("unknown column %q", columnName), parameter, columnName, 0)
	}
	if column.Type != "json" && column.Type != "jsonb" {
		return target{}, &Error{
			Reason: ReasonMalformedJSONPath, Parameter: parameter, Position: utf8.RuneCountInString(columnName) + 1,
			Message: fmt.Sprintf("column %q is %s: a JSON path needs a json or jsonb column", columnName, column.Type),
		}
	}
	resolved := target{name: name, sql: columnReference(qualifier, columnName), last: columnName}
	textResult := false
	for step := range strings.SplitSeq(path, "->") {
		key, asText := strings.CutPrefix(step, ">")
		if textResult || key == "" {
			return target{}, &Error{
				Reason: ReasonMalformedJSONPath, Parameter: parameter, Position: utf8.RuneCountInString(columnName) + 1,
				Message: fmt.Sprintf("%q is not a JSON path: write column->key, column->>key or column->0, with ->> only last", name),
			}
		}
		arrow := "->"
		if asText {
			arrow = "->>"
			textResult = true
		}
		if index, err := strconv.Atoi(key); err == nil {
			resolved.sql += arrow + strconv.Itoa(index)
		} else {
			resolved.sql += arrow + quoteLiteral(key)
		}
		resolved.last = key
	}
	resolved.sqlType = "jsonb"
	if textResult {
		resolved.sqlType = "text"
	} else {
		// -> on a json column gives json, which has no equality: compare as jsonb.
		resolved.sql = "(" + resolved.sql + ")::jsonb"
	}
	return resolved, nil
}

// placeTargetError places an error of resolveTarget in the parameter where the name starts at
// start, counted from 1: an unknown column points at the name, a bad path at its broken step.
func placeTargetError(err error, start int, parameter string) error {
	var queryError *Error
	if errors.As(err, &queryError) {
		queryError.Message += " in " + parameter
		queryError.Parameter = parameter
		if queryError.Reason == ReasonUnknownColumn {
			queryError.Position = start
		} else {
			queryError.Position += start - 1
		}
	}
	return err
}

// condition turns one filter value, such as "not.in.(1,2)", into SQL. Errors point at the
// character of the value where reading failed.
func (statement *builder) condition(filtered target, original string) (string, error) {
	expression, negated := strings.CutPrefix(original, "not.")
	operatorPosition := positionAfter(original[:len(original)-len(expression)])
	operator, value, found := strings.Cut(expression, ".")
	if !found {
		return "", &Error{
			Reason:    ReasonMalformedFilter,
			Message:   fmt.Sprintf("filter on %q must look like operator.value, for example eq.42", filtered.name),
			Parameter: filtered.name,
			Position:  operatorPosition,
			Expected:  filterOperators,
		}
	}
	valuePosition := operatorPosition + utf8.RuneCountInString(operator) + 1
	operator, argument, hasArgument := operatorArgument(operator)

	condition, err := statement.operatorCondition(filtered, operator, argument, hasArgument, value, valuePosition)
	if err != nil {
		var queryError *Error
		if errors.As(err, &queryError) && queryError.Position == 0 {
			queryError.Position = operatorPosition
		}
		return "", err
	}
	if negated {
		condition = "NOT (" + condition + ")"
	}
	return condition, nil
}

// operatorArgument splits "fts(english)" into fts and english, "eq(any)" into eq and any.
func operatorArgument(operator string) (name, argument string, found bool) {
	name, rest, found := strings.Cut(operator, "(")
	if !found || !strings.HasSuffix(rest, ")") {
		return operator, "", false
	}
	return name, strings.TrimSuffix(rest, ")"), true
}

func (statement *builder) operatorCondition(filtered target, operator, argument string, hasArgument bool, value string, valuePosition int) (string, error) {
	if hasArgument {
		if _, search := searchFunctions[operator]; search {
			return statement.search(filtered, operator, argument, value), nil
		}
		return statement.quantified(filtered, operator, argument, value, valuePosition)
	}
	name := filtered.sql
	switch {
	case comparisonOperators[operator] != "":
		// The value is sent as text and cast to the column type, so Postgres parses it the way
		// it parses any literal of that type, and rejects it if it does not fit.
		return fmt.Sprintf("%s %s CAST(%s::text AS %s)", name, comparisonOperators[operator], statement.bind(value), filtered.sqlType), nil
	case containmentOperators[operator] != "":
		return fmt.Sprintf("%s %s CAST(%s::text AS %s)", name, containmentOperators[operator], statement.bind(value), filtered.sqlType), nil
	case operator == "like" || operator == "ilike":
		return fmt.Sprintf(`%s::text %s %s::text ESCAPE '\'`, name, textOperators[operator], statement.bind(likePattern(value))), nil
	case operator == "match" || operator == "imatch":
		return fmt.Sprintf("%s::text %s %s::text", name, textOperators[operator], statement.bind(value)), nil
	case searchFunctions[operator] != "":
		return statement.search(filtered, operator, "", value), nil
	case operator == "isdistinct":
		return fmt.Sprintf("%s IS DISTINCT FROM CAST(%s::text AS %s)", name, statement.bind(value), filtered.sqlType), nil
	case operator == "is":
		keyword, known := isValues[value]
		if !known {
			return "", &Error{
				Reason:     ReasonInvalidIsValue,
				Message:    "is accepts null, true, false or unknown",
				Parameter:  filtered.name,
				Position:   valuePosition,
				Expected:   isKeywords,
				Suggestion: suggest.Closest(value, isKeywords),
			}
		}
		return fmt.Sprintf("%s IS %s", name, keyword), nil
	case operator == "in":
		values, err := parseList(value)
		if err != nil {
			err.Parameter = filtered.name
			err.Position += valuePosition - 1
			return "", err
		}
		return fmt.Sprintf("%s = ANY(CAST(%s::text[] AS %s[]))", name, statement.bind(values), filtered.sqlType), nil
	}
	return "", &Error{
		Reason:     ReasonUnknownOperator,
		Message:    fmt.Sprintf("unknown operator %q", operator),
		Parameter:  filtered.name,
		Expected:   filterOperators,
		Suggestion: suggest.Closest(operator, filterOperators),
	}
}

// search matches a full-text query. A tsvector column is compared as it is; any other goes
// through to_tsvector. The configuration, when given, is a bound value cast to regconfig.
func (statement *builder) search(filtered target, operator, configuration, value string) string {
	config := ""
	if configuration != "" {
		config = statement.bind(configuration) + "::text::regconfig, "
	}
	document := filtered.sql
	switch filtered.sqlType {
	case "tsvector":
	case "json", "jsonb":
		document = "to_tsvector(" + config + filtered.sql + ")"
	default:
		document = "to_tsvector(" + config + filtered.sql + "::text)"
	}
	return fmt.Sprintf("%s @@ %s(%s%s::text)", document, searchFunctions[operator], config, statement.bind(value))
}

// quantified compares with any or all of a list written as a Postgres array: {a,b,"c,d"}.
func (statement *builder) quantified(filtered target, operator, quantifier, value string, valuePosition int) (string, error) {
	if !slices.Contains(quantifiedOperators, operator) {
		return "", &Error{
			Reason:    ReasonUnknownOperator,
			Message:   fmt.Sprintf("operator %q takes no argument; (any) and (all) apply to %s", operator, strings.Join(quantifiedOperators, ", ")),
			Parameter: filtered.name,
			Expected:  quantifiedOperators,
		}
	}
	if quantifier != "any" && quantifier != "all" {
		return "", &Error{
			Reason:    ReasonUnknownQuantifier,
			Message:   fmt.Sprintf("unknown quantifier %q: use %s(any) or %s(all)", quantifier, operator, operator),
			Parameter: filtered.name,
			Expected:  []string{"any", "all"},
		}
	}
	if !strings.HasPrefix(value, "{") || !strings.HasSuffix(value, "}") {
		return "", &Error{
			Reason:    ReasonMalformedList,
			Message:   fmt.Sprintf("%s(%s) expects a list in braces, such as {1,2,3}", operator, quantifier),
			Parameter: filtered.name,
			Position:  valuePosition,
			Expected:  []string{"{"},
		}
	}
	keyword := strings.ToUpper(quantifier)
	switch {
	case comparisonOperators[operator] != "":
		return fmt.Sprintf("%s %s %s(CAST(%s::text AS %s[]))", filtered.sql, comparisonOperators[operator], keyword, statement.bind(value), filtered.sqlType), nil
	case operator == "like" || operator == "ilike":
		// LIKE ANY takes no ESCAPE clause: the backslash is its default.
		return fmt.Sprintf("%s::text %s %s(CAST(%s::text AS text[]))", filtered.sql, textOperators[operator], keyword, statement.bind(likePatterns(value))), nil
	default:
		return fmt.Sprintf("%s::text %s %s(CAST(%s::text AS text[]))", filtered.sql, textOperators[operator], keyword, statement.bind(value)), nil
	}
}

// quoteLiteral writes value as an SQL string literal. Postgres reads backslashes literally in
// such a literal, since standard_conforming_strings is on by default.
func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
