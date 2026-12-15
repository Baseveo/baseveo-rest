package query_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

var filterOperators = []string{"eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts"}

func TestReadErrorsSayWhereTheQueryIsWrongAndWhatWouldFit(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
		expected query.Error
	}{
		{
			name:     "mistyped filter column",
			rawQuery: "titel=eq.milk",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "titel"`, Parameter: "titel", Suggestion: "title"},
		},
		{
			name:     "mistyped column in select",
			rawQuery: "select=id,titel",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "titel" in select`, Parameter: "select", Position: 4, Suggestion: "title"},
		},
		{
			name:     "column in select with spaces around it",
			rawQuery: "select=id,%20nope",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "nope" in select`, Parameter: "select", Position: 5},
		},
		{
			name:     "mistyped column in order",
			rawQuery: "order=id,dnoe.desc",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "dnoe" in order`, Parameter: "order", Position: 4, Suggestion: "done"},
		},
		{
			name:     "unknown order modifier",
			rawQuery: "order=id.descending",
			expected: query.Error{Reason: query.ReasonUnknownOrderModifier, Message: `unknown order modifier "descending"`, Parameter: "order", Position: 4, Expected: []string{"asc", "desc", "nullsfirst", "nullslast"}},
		},
		{
			name:     "unknown operator",
			rawQuery: "id=zz.1",
			expected: query.Error{Reason: query.ReasonUnknownOperator, Message: `unknown operator "zz"`, Parameter: "id", Position: 1, Expected: filterOperators},
		},
		{
			name:     "unknown operator after not",
			rawQuery: "id=not.eqq.1",
			expected: query.Error{Reason: query.ReasonUnknownOperator, Message: `unknown operator "eqq"`, Parameter: "id", Position: 5, Expected: filterOperators, Suggestion: "eq"},
		},
		{
			name:     "filter without a value",
			rawQuery: "id=42",
			expected: query.Error{Reason: query.ReasonMalformedFilter, Message: `filter on "id" must look like operator.value, for example eq.42`, Parameter: "id", Position: 1, Expected: filterOperators},
		},
		{
			name:     "is with an unknown value",
			rawQuery: "done=is.yes",
			expected: query.Error{Reason: query.ReasonInvalidIsValue, Message: "is accepts null, true, false or unknown", Parameter: "done", Position: 4, Expected: []string{"null", "true", "false", "unknown"}},
		},
		{
			name:     "in without parentheses",
			rawQuery: "id=in.1,2",
			expected: query.Error{Reason: query.ReasonMalformedList, Message: "in expects a list such as in.(1,2,3)", Parameter: "id", Position: 4},
		},
		{
			name:     "in with an unclosed quote",
			rawQuery: `title=in.(a,"b,c)`,
			expected: query.Error{Reason: query.ReasonMalformedList, Message: "unclosed quote in list", Parameter: "title", Position: 7},
		},
		{
			name:     "in with an escaped closing quote",
			rawQuery: `title=in.("é","b\")`,
			expected: query.Error{Reason: query.ReasonMalformedList, Message: "unclosed quote in list", Parameter: "title", Position: 9},
		},
		{
			name:     "in with an unknown escape",
			rawQuery: `title=in.("é","b\n")`,
			expected: query.Error{Reason: query.ReasonMalformedList, Message: `in double quotes, a backslash must be followed by " or \`, Parameter: "title", Position: 11, Expected: []string{`\"`, `\\`}},
		},
		{
			name:     "negative limit",
			rawQuery: "limit=-1",
			expected: query.Error{Reason: query.ReasonInvalidInteger, Message: "limit must be a non-negative integer", Parameter: "limit"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(todos, parameters(t, test.rawQuery), maxRows, query.Options{})

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
			assert.ErrorIs(t, err, query.ErrInvalidQuery)
		})
	}
}

func TestAColumnTheCallerCannotUseIsNeverSuggested(t *testing.T) {
	accounts := query.Table{Schema: "public", Name: "accounts", Columns: []query.Column{
		{Name: "id", Type: "bigint"},
		{Name: "salary", Type: "integer", Inaccessible: true},
	}}

	_, err := query.BuildRead(accounts, parameters(t, "select=salry"), maxRows, query.Options{})

	var queryError *query.Error
	require.ErrorAs(t, err, &queryError)
	assert.Equal(t, query.ReasonUnknownColumn, queryError.Reason)
	assert.Empty(t, queryError.Suggestion)
}

func TestWriteErrorsSayWhereTheRequestIsWrong(t *testing.T) {
	tests := []struct {
		name     string
		build    func() error
		expected query.Error
	}{
		{
			name: "invalid JSON points at the faulty character",
			build: func() error {
				_, err := query.BuildInsert(todos, parameters(t, ""), []byte(`{"title": "milk",}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonInvalidBody, Message: "the body must be a JSON object or an array of objects", Parameter: query.BodyParameter, Position: 18},
		},
		{
			name: "position of invalid JSON counts characters, not bytes",
			build: func() error {
				_, err := query.BuildInsert(todos, parameters(t, ""), []byte(`{"title": "œufs" "x"}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonInvalidBody, Message: "the body must be a JSON object or an array of objects", Parameter: query.BodyParameter, Position: 18},
		},
		{
			name: "mistyped column in the body",
			build: func() error {
				_, err := query.BuildInsert(todos, parameters(t, ""), []byte(`{"titel":"milk"}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "titel" in body`, Parameter: query.BodyParameter, Suggestion: "title"},
		},
		{
			name: "empty array",
			build: func() error {
				_, err := query.BuildInsert(todos, parameters(t, ""), []byte(`[]`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonEmptyBody, Message: "the body must contain at least one row", Parameter: query.BodyParameter},
		},
		{
			name: "read parameter on a write",
			build: func() error {
				_, err := query.BuildInsert(todos, parameters(t, "limit=1"), []byte(`{"title":"milk"}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonUnexpectedParameter, Message: "limit is only accepted on GET", Parameter: "limit", Expected: []string{"select", "on_conflict"}},
		},
		{
			name: "update without a filter",
			build: func() error {
				_, err := query.BuildUpdate(todos, parameters(t, ""), []byte(`{"done":true}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonMissingFilter, Message: "add at least one filter, for example id=eq.1"},
		},
		{
			name: "update with an empty object",
			build: func() error {
				_, err := query.BuildUpdate(todos, parameters(t, "id=eq.1"), []byte(`{}`), query.Options{})
				return err
			},
			expected: query.Error{Reason: query.ReasonEmptyBody, Message: "the body must set at least one column", Parameter: query.BodyParameter},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.build()

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
		})
	}
}

func TestCallErrorsNameTheArgumentsThatWouldFit(t *testing.T) {
	addTodo := query.Function{Schema: "public", Name: "add_todo", Arguments: []query.Argument{{Name: "title", Type: "text"}, {Name: "done", Type: "boolean", HasDefault: true}}}
	addTodoWithTags := query.Function{Schema: "public", Name: "add_todo", Arguments: []query.Argument{{Name: "title", Type: "text"}, {Name: "tags", Type: "text[]"}}}
	tests := []struct {
		name     string
		versions []query.Function
		body     string
		expected query.Error
	}{
		{
			name:     "mistyped argument",
			versions: []query.Function{addTodo},
			body:     `{"titel":"milk"}`,
			expected: query.Error{Reason: query.ReasonUnknownArgument, Message: `unknown argument "titel"`, Parameter: query.BodyParameter, Suggestion: "title"},
		},
		{
			name:     "known arguments that fit no version",
			versions: []query.Function{addTodo, addTodoWithTags},
			body:     `{"done":true,"tags":["x"]}`,
			expected: query.Error{Reason: query.ReasonNoMatchingVersion, Message: "no version of the function takes exactly the arguments done, tags", Parameter: query.BodyParameter, Expected: []string{"title, done (optional)", "title, tags"}},
		},
		{
			name:     "arguments that fit several versions",
			versions: []query.Function{addTodo, addTodo},
			body:     `{"title":"milk"}`,
			expected: query.Error{Reason: query.ReasonAmbiguousVersion, Message: "several versions of the function take the arguments title", Parameter: query.BodyParameter},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := post(test.versions, parameters(t, ""), test.body)

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
		})
	}
}
