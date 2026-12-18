package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/baseveo/baseveo-go/suggest"
)

// Argument is an input argument of a function, as described by the Postgres catalog.
type Argument struct {
	Name string
	// Type is the SQL type as format_type prints it, for example "integer" or "text[]".
	Type string
	// HasDefault is true when the call may leave the argument out.
	HasDefault bool
}

// Function is one version of a function of the API schema; overloads share a name.
type Function struct {
	Schema      string
	Name        string
	Arguments   []Argument
	ReturnsSet  bool
	ReturnsVoid bool
	// ExactType is set when the function returns a single value, or a set of them, of exact
	// numbers: numeric, bigint, numeric[] or bigint[], as for Column.ExactType.
	ExactType string
	// Columns are those of the rows the function returns, when it returns rows of a table,
	// a composite type, or several OUT or TABLE columns; empty for a single value.
	Columns []Column
	// Variadic marks the last argument as VARIADIC: it takes an array.
	Variadic bool
	// Unnamed marks a function whose only argument has no name and takes the request body:
	// its type is json, jsonb, text or bytea.
	Unnamed bool
}

// CallRequest is a call to a function as the client sent it.
type CallRequest struct {
	Versions []Function
	// ReadOnly calls come by GET: their arguments are in the query string and the call may
	// not write.
	ReadOnly   bool
	Parameters url.Values
	Body       []byte
	MaxRows    int
	Options    Options
}

// UnnamedTypes are the types an unnamed argument may have: the body is passed as one of them.
var UnnamedTypes = []string{"json", "jsonb", "text", "bytea"}

func (function Function) identifier() string {
	return quoteIdentifier(function.Schema) + "." + quoteIdentifier(function.Name)
}

func (function Function) argument(name string) (Argument, bool) {
	for _, argument := range function.Arguments {
		if argument.Name == name {
			return argument, true
		}
	}
	return Argument{}, false
}

// accepts reports whether a call giving exactly these argument names fits the function.
func (function Function) accepts(given []string) bool {
	for _, name := range given {
		if _, found := function.argument(name); !found {
			return false
		}
	}
	for _, argument := range function.Arguments {
		if !argument.HasDefault && !slices.Contains(given, argument.Name) {
			return false
		}
	}
	return true
}

// BuildCall builds a call to the version of a function that takes the arguments given: named
// in the JSON object body of a POST, or in the query string of a GET. Arguments are converted by
// json_to_record to the types the catalog gives, so arrays and JSON values work as they do in a
// row insert. A function that returns rows is read like a table, with select, filters, order,
// pagination and counting; otherwise the statement returns a JSON array for a set, null for
// void, and the JSON value for anything else.
func BuildCall(request CallRequest) (Statement, error) {
	if len(request.Versions) == 1 && request.Versions[0].Unnamed {
		return buildBodyCall(request)
	}
	arguments, filters, err := callArguments(request)
	if err != nil {
		return Statement{}, err
	}
	given := slices.Sorted(maps.Keys(arguments))
	function, err := chooseVersion(request.Versions, given)
	if err != nil {
		return Statement{}, err
	}
	from := func(statement *builder) (string, error) {
		return namedCall(statement, function, arguments)
	}
	return finishCall(request, function, filters, from)
}

// callArguments splits what the client sent into the function's arguments and the remaining
// query parameters, which filter its result.
func callArguments(request CallRequest) (map[string]json.RawMessage, url.Values, error) {
	if !request.ReadOnly {
		arguments, err := decodeArguments(request.Body)
		return arguments, request.Parameters, err
	}
	known := map[string]bool{}
	for _, version := range request.Versions {
		for _, argument := range version.Arguments {
			known[argument.Name] = true
		}
	}
	arguments := map[string]json.RawMessage{}
	filters := url.Values{}
	for name, values := range request.Parameters {
		if !known[name] {
			filters[name] = values
			continue
		}
		// One value is a string, which json_to_record parses as the argument's type; a
		// repeated parameter is an array, for a VARIADIC argument or an array type.
		var value any = values[0]
		if len(values) > 1 {
			value = values
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, nil, fmt.Errorf("encode argument %q: %w", name, err)
		}
		arguments[name] = encoded
	}
	return arguments, filters, nil
}

// namedCall writes the call of function with its arguments, bound into statement as one JSON
// object.
func namedCall(statement *builder, function Function, arguments map[string]json.RawMessage) (string, error) {
	if len(arguments) == 0 {
		return function.identifier() + "() AS result", nil
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return "", fmt.Errorf("encode arguments: %w", err)
	}
	var definitions, named []string
	// Argument order, so the same call always gives the same SQL.
	for index, argument := range function.Arguments {
		if _, present := arguments[argument.Name]; !present {
			continue
		}
		name := quoteIdentifier(argument.Name)
		definitions = append(definitions, name+" "+argument.Type)
		passed := name + " => arguments." + name
		if function.Variadic && index == len(function.Arguments)-1 {
			passed = "VARIADIC " + passed
		}
		named = append(named, passed)
	}
	return fmt.Sprintf(
		"json_to_record(%s::json) AS arguments(%s) CROSS JOIN LATERAL %s(%s) AS result",
		statement.bind(string(encoded)), strings.Join(definitions, ", "), function.identifier(), strings.Join(named, ", "),
	), nil
}

// buildBodyCall passes the whole body to a function whose only argument has no name.
func buildBodyCall(request CallRequest) (Statement, error) {
	function := request.Versions[0]
	if request.ReadOnly {
		return Statement{}, &Error{
			Reason:  ReasonBodyRequired,
			Message: fmt.Sprintf("%s takes the request body as its argument: call it with POST", function.Name),
		}
	}
	argumentType := function.Arguments[0].Type
	var value any = string(request.Body)
	switch argumentType {
	case "bytea":
		value = request.Body
	case "json", "jsonb":
		if !json.Valid(request.Body) {
			return Statement{}, invalidJSON("the body must be JSON", request.Body, json.Unmarshal(request.Body, new(any)))
		}
	}
	from := func(statement *builder) (string, error) {
		return fmt.Sprintf("%s(%s::%s) AS result", function.identifier(), statement.bind(value), argumentType), nil
	}
	return finishCall(request, function, request.Parameters, from)
}

// finishCall reads the result of the call that from writes: like a table when the function
// returns rows, as a single JSON value otherwise.
func finishCall(request CallRequest, function Function, filters url.Values, from func(statement *builder) (string, error)) (Statement, error) {
	if function.ReturnsSet && len(function.Columns) > 0 {
		var fromError error
		result := Table{
			Schema: function.Schema, Name: function.Name, Columns: function.Columns,
			from: func(statement *builder) string {
				call, err := from(statement)
				if err != nil && fromError == nil {
					fromError = err
				}
				return "(SELECT result.* FROM " + call + ")"
			},
		}
		statement, err := BuildRead(result, filters, request.MaxRows, request.Options)
		if fromError != nil {
			return Statement{}, fromError
		}
		statement.ReadOnly = request.ReadOnly
		return statement, err
	}

	if err := rejectParameters(function, filters); err != nil {
		return Statement{}, err
	}
	if request.Options.Count != CountNone || request.Options.Single {
		return Statement{}, &Error{
			Reason:  ReasonNotRowsResult,
			Message: fmt.Sprintf("%s does not return rows: counting and single objects apply to functions that return a set of rows", function.Name),
		}
	}
	statement := &builder{}
	source, err := from(statement)
	if err != nil {
		return Statement{}, err
	}
	result := "result"
	if function.ExactType != "" {
		result = exactAsText(result, function.ExactType)
	}
	switch {
	case function.ReturnsSet:
		statement.sql = "SELECT coalesce(json_agg(" + result + "), '[]'::json)::text FROM " + source
	case function.ReturnsVoid:
		statement.sql = "SELECT 'null' FROM " + source
	case slices.ContainsFunc(function.Columns, func(column Column) bool { return column.ExactType != "" }):
		// One row whose exact numbers are written as text: it is rebuilt from its columns.
		columns := everyColumn(Table{Columns: function.Columns}, "result")
		statement.sql = `SELECT coalesce(to_json("exact"), 'null'::json)::text FROM (SELECT ` + strings.Join(columns, ", ") + " FROM " + source + `) AS "exact"`
	default:
		statement.sql = "SELECT coalesce(to_json(" + result + "), 'null'::json)::text FROM " + source
	}
	built := statement.build()
	built.ReadOnly = request.ReadOnly
	return built, nil
}

// rejectParameters refuses the query parameters sent to a function whose result is not a set of
// rows: there is nothing to select, filter, order or paginate.
func rejectParameters(function Function, parameters url.Values) error {
	if len(parameters) == 0 {
		return nil
	}
	name := slices.Sorted(maps.Keys(parameters))[0]
	var argumentNames []string
	for _, argument := range function.Arguments {
		argumentNames = append(argumentNames, argument.Name)
	}
	return &Error{
		Reason: ReasonNotRowsResult,
		Message: fmt.Sprintf("unexpected parameter %q: %s does not return a set of rows, so select, filters, order and pagination do not apply",
			name, function.Name),
		Parameter:  name,
		Suggestion: suggest.Closest(name, argumentNames),
	}
}

func decodeArguments(body []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	arguments := map[string]json.RawMessage{}
	if len(trimmed) == 0 {
		return arguments, nil
	}
	const message = "the body must be a JSON object of named arguments"
	if !bytes.HasPrefix(trimmed, []byte("{")) {
		return nil, &Error{Reason: ReasonInvalidBody, Message: message, Parameter: BodyParameter}
	}
	if err := json.Unmarshal(body, &arguments); err != nil {
		return nil, invalidJSON(message, body, err)
	}
	return arguments, nil
}

func chooseVersion(versions []Function, given []string) (Function, error) {
	if err := rejectUnknownArguments(versions, given); err != nil {
		return Function{}, err
	}
	var matching []Function
	for _, version := range versions {
		if version.accepts(given) {
			matching = append(matching, version)
		}
	}
	switch len(matching) {
	case 1:
		return matching[0], nil
	case 0:
		return Function{}, &Error{
			Reason:    ReasonNoMatchingVersion,
			Message:   "no version of the function takes exactly the arguments " + describe(given),
			Parameter: BodyParameter,
			Expected:  signatures(versions),
		}
	default:
		return Function{}, &Error{
			Reason:    ReasonAmbiguousVersion,
			Message:   "several versions of the function take the arguments " + describe(given),
			Parameter: BodyParameter,
		}
	}
}

// rejectUnknownArguments names the first argument, in alphabetical order, that no version of the
// function takes: usually a typo, worth reporting before the broader "no version fits".
func rejectUnknownArguments(versions []Function, given []string) error {
	var known []string
	for _, version := range versions {
		for _, argument := range version.Arguments {
			if !slices.Contains(known, argument.Name) {
				known = append(known, argument.Name)
			}
		}
	}
	for _, name := range slices.Sorted(slices.Values(given)) {
		if !slices.Contains(known, name) {
			return &Error{
				Reason:     ReasonUnknownArgument,
				Message:    fmt.Sprintf("unknown argument %q", name),
				Parameter:  BodyParameter,
				Suggestion: suggest.Closest(name, known),
			}
		}
	}
	return nil
}

// signatures describes the arguments each version takes, in declaration order, so a caller can
// pick the call that fits: "title, done (optional)".
func signatures(versions []Function) []string {
	var described []string
	for _, version := range versions {
		var arguments []string
		for _, argument := range version.Arguments {
			if argument.HasDefault {
				arguments = append(arguments, argument.Name+" (optional)")
			} else {
				arguments = append(arguments, argument.Name)
			}
		}
		if len(arguments) == 0 {
			described = append(described, "(none)")
		} else {
			described = append(described, strings.Join(arguments, ", "))
		}
	}
	slices.Sort(described)
	return slices.Compact(described)
}

func describe(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	sorted := slices.Sorted(slices.Values(names))
	return strings.Join(sorted, ", ")
}
