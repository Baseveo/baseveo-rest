package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/baseveo/baseveo-rest/internal/suggest"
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
}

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

// BuildCall builds a call to the version of a function that takes the arguments named in the
// JSON object body. Arguments are converted by json_to_record to the types the catalog gives,
// so arrays and JSON values work as they do in a row insert. The statement returns a JSON
// array for a set-returning function, null for a void one, and the JSON value otherwise.
func BuildCall(versions []Function, parameters url.Values, body []byte) (Statement, error) {
	if err := rejectUnexpected(parameters, nil, false); err != nil {
		return Statement{}, err
	}
	arguments, err := decodeArguments(body)
	if err != nil {
		return Statement{}, err
	}
	given := make([]string, 0, len(arguments))
	for name := range arguments {
		given = append(given, name)
	}
	function, err := chooseVersion(versions, given)
	if err != nil {
		return Statement{}, err
	}

	statement := &builder{}
	source := function.identifier() + "() AS result"
	if len(given) > 0 {
		encoded, err := json.Marshal(arguments)
		if err != nil {
			return Statement{}, fmt.Errorf("encode arguments: %w", err)
		}
		var definitions, named []string
		// Argument order, so the same call always gives the same SQL.
		for _, argument := range function.Arguments {
			if _, present := arguments[argument.Name]; !present {
				continue
			}
			name := quoteIdentifier(argument.Name)
			definitions = append(definitions, name+" "+argument.Type)
			named = append(named, name+" => arguments."+name)
		}
		source = fmt.Sprintf(
			"json_to_record(%s::json) AS arguments(%s) CROSS JOIN LATERAL %s(%s) AS result",
			statement.bind(string(encoded)), strings.Join(definitions, ", "), function.identifier(), strings.Join(named, ", "),
		)
	}

	switch {
	case function.ReturnsSet:
		statement.sql = "SELECT coalesce(json_agg(result), '[]'::json)::text FROM " + source
	case function.ReturnsVoid:
		statement.sql = "SELECT 'null' FROM " + source
	default:
		statement.sql = "SELECT coalesce(to_json(result), 'null'::json)::text FROM " + source
	}
	return statement.build(), nil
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
