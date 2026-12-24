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

// post builds a call made by POST, with the body and the query parameters given.
func post(versions []query.Function, parameters url.Values, body string) (query.Statement, error) {
	return query.BuildCall(query.CallRequest{Versions: versions, Parameters: parameters, Body: []byte(body), MaxRows: maxRows})
}

// get builds a call made by GET, with the options given.
func get(t *testing.T, versions []query.Function, rawQuery string, options query.Options) (query.Statement, error) {
	t.Helper()
	return query.BuildCall(query.CallRequest{Versions: versions, ReadOnly: true, Parameters: parameters(t, rawQuery), MaxRows: maxRows, Options: options})
}

func TestBuildCallPassesNamedArgumentsThroughJSONToRecord(t *testing.T) {
	statement, err := post([]query.Function{addTodo}, url.Values{}, `{"tags":["a"],"title":"milk"}`)

	require.NoError(t, err)
	assert.Equal(t,
		`SELECT coalesce(to_json(result), 'null'::json)::text FROM json_to_record($1::json) AS arguments("title" text, "tags" text[]) `+
			`CROSS JOIN LATERAL "public"."add_todo"("title" => arguments."title", "tags" => arguments."tags") AS result`,
		statement.SQL)
	assert.Equal(t, []any{`{"tags":["a"],"title":"milk"}`}, statement.Arguments)
}

func TestBuildCallLeavesDefaultedArgumentsOut(t *testing.T) {
	statement, err := post([]query.Function{addTodo}, url.Values{}, `{"title":"milk"}`)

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
			statement, err := post([]query.Function{test.function}, url.Values{}, "")

			require.NoError(t, err)
			assert.Equal(t, test.expectedSQL, statement.SQL)
			assert.Empty(t, statement.Arguments)
		})
	}
}

func TestBuildCallPicksTheVersionMatchingTheArgumentNames(t *testing.T) {
	byTitle := query.Function{Schema: "public", Name: "find", Arguments: []query.Argument{{Name: "title", Type: "text"}}}
	byID := query.Function{Schema: "public", Name: "find", Arguments: []query.Argument{{Name: "id", Type: "bigint"}}}

	statement, err := post([]query.Function{byTitle, byID}, url.Values{}, `{"id":4}`)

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
		{name: "query parameter", versions: []query.Function{addTodo}, query: "select=id", body: `{"title":"x"}`, wantError: "does not return a set of rows"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := post(test.versions, parameters(t, test.query), test.body)

			require.ErrorIs(t, err, query.ErrInvalidQuery)
			assert.ErrorContains(t, err, test.wantError)
		})
	}
}

var searchTodos = query.Function{
	Schema:     "public",
	Name:       "search_todos",
	Arguments:  []query.Argument{{Name: "term", Type: "text"}},
	ReturnsSet: true,
	Columns:    []query.Column{{Name: "id", Type: "bigint"}, {Name: "title", Type: "text"}},
}

func TestGetCallsTakeArgumentsFromTheQueryStringAndRunReadOnly(t *testing.T) {
	statement, err := get(t, []query.Function{addTodo}, "title=milk", query.Options{})

	require.NoError(t, err)
	assert.True(t, statement.ReadOnly)
	assert.Equal(t, []any{`{"title":"milk"}`}, statement.Arguments)
}

func TestPostCallsAreNotReadOnly(t *testing.T) {
	statement, err := post([]query.Function{addTodo}, url.Values{}, `{"title":"milk"}`)

	require.NoError(t, err)
	assert.False(t, statement.ReadOnly)
}

func TestARepeatedGetParameterIsPassedAsAnArray(t *testing.T) {
	statement, err := get(t, []query.Function{addTodo}, "title=milk&tags=a&tags=b", query.Options{})

	require.NoError(t, err)
	assert.Equal(t, []any{`{"tags":["a","b"],"title":"milk"}`}, statement.Arguments)
}

func TestRowsOfAFunctionAreReadLikeATable(t *testing.T) {
	statement, err := get(t, []query.Function{searchTodos}, "term=milk&select=title&id=gt.3&order=id.desc&limit=2", query.Options{})

	require.NoError(t, err)
	assert.Equal(t,
		`SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT "title" `+
			`FROM (SELECT result.* FROM json_to_record($1::json) AS arguments("term" text) CROSS JOIN LATERAL "public"."search_todos"("term" => arguments."term") AS result) AS "search_todos" `+
			`WHERE "id" > CAST($2::text AS bigint) ORDER BY "search_todos"."id" DESC LIMIT $3 OFFSET $4) AS selected`,
		statement.SQL)
	assert.Equal(t, []any{`{"term":"milk"}`, "3", 2, 0}, statement.Arguments)
}

func TestRowsOfAFunctionCanBeCounted(t *testing.T) {
	statement, err := get(t, []query.Function{searchTodos}, "term=milk&id=gt.3", query.Options{Count: query.CountExact})

	require.NoError(t, err)
	require.NotNil(t, statement.Count)
	assert.Contains(t, statement.Count.Source, `"public"."search_todos"("term" => arguments."term") AS result) AS "search_todos" WHERE "id" > CAST($2::text AS bigint)`)
	assert.Equal(t, []any{`{"term":"milk"}`, "3"}, statement.Count.Arguments)
	assert.False(t, statement.Count.InRead, "the function is counted by its own call")
}

func TestAVariadicArgumentIsPassedAsVariadic(t *testing.T) {
	sum := query.Function{Schema: "public", Name: "total", Arguments: []query.Argument{{Name: "numbers", Type: "integer[]"}}, Variadic: true}

	statement, err := get(t, []query.Function{sum}, "numbers=1&numbers=2", query.Options{})

	require.NoError(t, err)
	assert.Contains(t, statement.SQL, `"public"."total"(VARIADIC "numbers" => arguments."numbers")`)
	assert.Equal(t, []any{`{"numbers":["1","2"]}`}, statement.Arguments)
}

func TestAnUnnamedArgumentReceivesTheWholeBody(t *testing.T) {
	tests := []struct {
		name              string
		argumentType      string
		body              string
		expectedSQL       string
		expectedArguments []any
	}{
		{name: "json", argumentType: "jsonb", body: `[1,2]`, expectedSQL: `"public"."echo"($1::jsonb)`, expectedArguments: []any{`[1,2]`}},
		{name: "text", argumentType: "text", body: `hello`, expectedSQL: `"public"."echo"($1::text)`, expectedArguments: []any{"hello"}},
		{name: "bytes", argumentType: "bytea", body: "raw bytes", expectedSQL: `"public"."echo"($1::bytea)`, expectedArguments: []any{[]byte("raw bytes")}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			echo := query.Function{Schema: "public", Name: "echo", Arguments: []query.Argument{{Type: test.argumentType}}, Unnamed: true}

			statement, err := post([]query.Function{echo}, url.Values{}, test.body)

			require.NoError(t, err)
			assert.Contains(t, statement.SQL, test.expectedSQL)
			assert.Equal(t, test.expectedArguments, statement.Arguments)
		})
	}
}

func TestCallsThatDoNotFitTheResultAreRefused(t *testing.T) {
	echo := query.Function{Schema: "public", Name: "echo", Arguments: []query.Argument{{Type: "jsonb"}}, Unnamed: true}
	tests := []struct {
		name           string
		call           func() (query.Statement, error)
		expectedReason string
	}{
		{name: "unnamed argument by GET", call: func() (query.Statement, error) { return get(t, []query.Function{echo}, "", query.Options{}) }, expectedReason: query.ReasonBodyRequired},
		{name: "invalid JSON for an unnamed json argument", call: func() (query.Statement, error) { return post([]query.Function{echo}, url.Values{}, `{`) }, expectedReason: query.ReasonInvalidBody},
		{name: "count on a single value", call: func() (query.Statement, error) {
			return get(t, []query.Function{addTodo}, "title=milk", query.Options{Count: query.CountExact})
		}, expectedReason: query.ReasonNotRowsResult},
		{name: "object of a single value", call: func() (query.Statement, error) {
			return get(t, []query.Function{addTodo}, "title=milk", query.Options{Single: true})
		}, expectedReason: query.ReasonNotRowsResult},
		{name: "filter on a single value", call: func() (query.Statement, error) {
			return get(t, []query.Function{addTodo}, "title=milk&id=eq.1", query.Options{})
		}, expectedReason: query.ReasonNotRowsResult},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.call()

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expectedReason, queryError.Reason)
		})
	}
}
