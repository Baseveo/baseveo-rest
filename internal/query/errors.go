package query

import (
	"unicode/utf8"

	"github.com/baseveo/baseveo-go/suggest"
)

// Reasons of an Error: one per case a client may want to handle on its own. They are part of
// the API and documented in the README, so they never change once released.
const (
	ReasonUnknownColumn          = "unknown_column"
	ReasonUnknownOperator        = "unknown_operator"
	ReasonMalformedFilter        = "malformed_filter"
	ReasonInvalidIsValue         = "invalid_is_value"
	ReasonMalformedList          = "malformed_list"
	ReasonUnknownOrderModifier   = "unknown_order_modifier"
	ReasonInvalidInteger         = "invalid_integer"
	ReasonUnexpectedParameter    = "unexpected_parameter"
	ReasonMissingFilter          = "missing_filter"
	ReasonInvalidBody            = "invalid_body"
	ReasonEmptyBody              = "empty_body"
	ReasonTooManyRowShapes       = "too_many_row_shapes"
	ReasonUnknownArgument        = "unknown_argument"
	ReasonNoMatchingVersion      = "no_matching_version"
	ReasonAmbiguousVersion       = "ambiguous_version"
	ReasonSelectWithMinimal      = "select_with_minimal_return"
	ReasonMalformedLogicalFilter = "malformed_logical_filter"
	ReasonMalformedSelect        = "malformed_select"
	ReasonMalformedJSONPath      = "malformed_json_path"
	ReasonUnknownQuantifier      = "unknown_quantifier"
	ReasonBodyRequired           = "body_required"
	ReasonNotRowsResult          = "not_rows_result"
	ReasonUnknownRelationship    = "unknown_relationship"
	ReasonAmbiguousRelationship  = "ambiguous_relationship"
	ReasonTooManyRelationships   = "too_many_relationships"
	ReasonInnerOnWrite           = "inner_on_write"

	ReasonOnConflictWithoutResolution = "on_conflict_without_resolution"
	ReasonMissingConflictTarget       = "missing_conflict_target"
	ReasonMissingPrimaryKey           = "missing_primary_key"
	ReasonInvalidPutFilter            = "invalid_put_filter"
	ReasonIncompleteRow               = "incomplete_row"
	ReasonPrimaryKeyMismatch          = "primary_key_mismatch"
)

// BodyParameter names the request body in Error.Parameter.
const BodyParameter = "body"

// Error explains why a request cannot be turned into SQL, precisely enough for a client or a
// developer to fix the request without guessing. It unwraps to ErrInvalidQuery.
type Error struct {
	Reason  string
	Message string
	// Parameter is the URL parameter at fault, or BodyParameter.
	Parameter string
	// Position is the character of the parameter value (or of the body) where reading failed,
	// counted from 1; 0 when the whole parameter is at fault.
	Position int
	// Expected lists what would have been accepted at Position.
	Expected []string
	// Suggestion is the known name closest to an unknown one, if one is close enough.
	Suggestion string
}

func (queryError *Error) Error() string {
	return ErrInvalidQuery.Error() + ": " + queryError.Message
}

func (queryError *Error) Unwrap() error {
	return ErrInvalidQuery
}

// positionAfter is the 1-based character position that follows prefix, so that positions stay
// right when values hold multi-byte characters.
func positionAfter(prefix string) int {
	return utf8.RuneCountInString(prefix) + 1
}

func (table Table) closestColumn(name string) string {
	names := make([]string, 0, len(table.Columns))
	for _, column := range table.Columns {
		if !column.Inaccessible {
			names = append(names, column.Name)
		}
	}
	return suggest.Closest(name, names)
}

func unknownColumn(table Table, message, parameter, name string, position int) *Error {
	return &Error{
		Reason:     ReasonUnknownColumn,
		Message:    message,
		Parameter:  parameter,
		Position:   position,
		Suggestion: table.closestColumn(name),
	}
}
