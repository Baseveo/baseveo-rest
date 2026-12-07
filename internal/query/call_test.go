package query_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

var addTodo = query.Function{
	Schema: "public",
	Name:   "add_todo",
	Arguments: []query.Argument{
		{Name: "title", Type: "text"},
		{Name: "tags", Type: "text[]", HasDefault: true},
	},
}

func TestBuildCallPassesNamedArgumentsThroughJSONToRecord(t *testing.T) {
	statement, err := query.BuildCall([]query.Function{addTodo}, url.Values{}, []byte(`{"tags":["a"],"title":"milk"}`))

	require.NoError(t, err)
	assert.Equal(t,
		`SELECT coalesce(to_json(result), 'null'::json)::text FROM json_to_record($1::json) AS arguments("title" text, "tags" text[]) `+
			`CROSS JOIN LATERAL "public"."add_todo"("title" => arguments."title", "tags" => arguments."tags") AS result`,
		statement.SQL)
	assert.Equal(t, []any{`{"tags":["a"],"title":"milk"}`}, statement.Arguments)
}

func TestBuildCallLeavesDefaultedArgumentsOut(t *testing.T) {
	statement, err := query.BuildCall([]query.Function{addTodo}, url.Values{}, []byte(`{"title":"milk"}`))

	require.NoError(t, err)
	assert.Contains(t, statement.SQL, `AS arguments("title" text) CROSS JOIN LATERAL "public"."add_todo"("title" => arguments."title")`)
}

func TestBuildCallShapesTheResultByReturnType(t *testing.T) {
	tests := []struct {
		name        string
		function    query.Function
		expectedSQL string
	}{
		{
			name:        "set of rows",
			function:    query.Function{Schema: "public", Name: "open_todos", ReturnsSet: true},
			expectedSQL: `SELECT coalesce(json_agg(result), '[]'::json)::text FROM "public"."open_todos"() AS result`,
		},
		{
			name:        "void",
			function:    query.Function{Schema: "public", Name: "purge"},
			expectedSQL: `SELECT coalesce(to_json(result), 'null'::json)::text FROM "public"."purge"() AS result`,
		},
		{
			name:        "nothing returned",
			function:    query.Function{Schema: "public", Name: "purge", ReturnsVoid: true},
			expectedSQL: `SELECT 'null' FROM "public"."purge"() AS result`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := query.BuildCall([]query.Function{test.function}, url.Values{}, nil)

			require.NoError(t, err)
			assert.Equal(t, test.expectedSQL, statement.SQL)
			assert.Empty(t, statement.Arguments)
		})
	}
}

func TestBuildCallPicksTheVersionMatchingTheArgumentNames(t *testing.T) {
	byTitle := query.Function{Schema: "public", Name: "find", Arguments: []query.Argument{{Name: "title", Type: "text"}}}
	byID := query.Function{Schema: "public", Name: "find", Arguments: []query.Argument{{Name: "id", Type: "bigint"}}}

	statement, err := query.BuildCall([]query.Function{byTitle, byID}, url.Values{}, []byte(`{"id":4}`))

	require.NoError(t, err)
	assert.Contains(t, statement.SQL, `arguments("id" bigint)`)
}

func TestBuildCallRefusesCallsThatFitNoSingleVersion(t *testing.T) {
	optionalA := query.Function{Schema: "public", Name: "f", Arguments: []query.Argument{{Name: "a", Type: "int", HasDefault: true}}}
	optionalB := query.Function{Schema: "public", Name: "f", Arguments: []query.Argument{{Name: "b", Type: "int", HasDefault: true}}}
	tests := []struct {
		name      string
		versions  []query.Function
		query     string
		body      string
		wantError string
	}{
		{name: "unknown argument", versions: []query.Function{addTodo}, body: `{"title":"x","owner":"me"}`, wantError: `unknown argument "owner"`},
		{name: "missing required argument", versions: []query.Function{addTodo}, body: `{"tags":[]}`, wantError: "no version"},
		{name: "ambiguous overloads", versions: []query.Function{optionalA, optionalB}, body: `{}`, wantError: "several versions"},
		{name: "array body", versions: []query.Function{addTodo}, body: `[{"title":"x"}]`, wantError: "JSON object of named arguments"},
		{name: "query parameter", versions: []query.Function{addTodo}, query: "select=id", body: `{"title":"x"}`, wantError: "select is only accepted on GET"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildCall(test.versions, parameters(t, test.query), []byte(test.body))

			require.ErrorIs(t, err, query.ErrInvalidQuery)
			assert.ErrorContains(t, err, test.wantError)
		})
	}
}
