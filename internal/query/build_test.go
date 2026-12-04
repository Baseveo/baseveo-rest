package query_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

const maxRows = 100

var todos = query.Table{
	Schema: "public",
	Name:   "todos",
	Columns: []query.Column{
		{Name: "id", Type: "bigint"},
		{Name: "title", Type: "text"},
		{Name: "done", Type: "boolean"},
		{Name: "Due Date", Type: "timestamp with time zone"},
	},
}

func parameters(t *testing.T, rawQuery string) url.Values {
	t.Helper()
	values, err := url.ParseQuery(rawQuery)
	require.NoError(t, err)
	return values
}

func TestBuildReadTranslatesTheQueryString(t *testing.T) {
	tests := []struct {
		name              string
		rawQuery          string
		expectedSQL       string
		expectedArguments []any
	}{
		{
			name:              "all columns, capped at max rows",
			rawQuery:          "",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" LIMIT $1 OFFSET $2) AS selected`,
			expectedArguments: []any{100, 0},
		},
		{
			name:              "selected columns, quoted",
			rawQuery:          "select=id,Due Date",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT "id", "Due Date" FROM "public"."todos" LIMIT $1 OFFSET $2) AS selected`,
			expectedArguments: []any{100, 0},
		},
		{
			name:              "comparison cast to the column type",
			rawQuery:          "id=gte.10",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "id" >= CAST($1::text AS bigint) LIMIT $2 OFFSET $3) AS selected`,
			expectedArguments: []any{"10", 100, 0},
		},
		{
			name:              "filters combined with AND, in column order",
			rawQuery:          "title=eq.milk&done=is.false",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "done" IS FALSE AND "title" = CAST($1::text AS text) LIMIT $2 OFFSET $3) AS selected`,
			expectedArguments: []any{"milk", 100, 0},
		},
		{
			name:              "two filters on one column",
			rawQuery:          "id=gt.1&id=lt.5",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "id" > CAST($1::text AS bigint) AND "id" < CAST($2::text AS bigint) LIMIT $3 OFFSET $4) AS selected`,
			expectedArguments: []any{"1", "5", 100, 0},
		},
		{
			name:              "value containing dots",
			rawQuery:          "title=eq.v1.2.3",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "title" = CAST($1::text AS text) LIMIT $2 OFFSET $3) AS selected`,
			expectedArguments: []any{"v1.2.3", 100, 0},
		},
		{
			name:              "ilike with star wildcards",
			rawQuery:          "title=ilike.*milk*",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "title"::text ILIKE $1::text LIMIT $2 OFFSET $3) AS selected`,
			expectedArguments: []any{"%milk%", 100, 0},
		},
		{
			name:              "in list with a quoted comma",
			rawQuery:          `title=in.(milk,"eggs, large")`,
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE "title" = ANY(CAST($1::text[] AS text[])) LIMIT $2 OFFSET $3) AS selected`,
			expectedArguments: []any{[]string{"milk", "eggs, large"}, 100, 0},
		},
		{
			name:              "negated filter",
			rawQuery:          "done=not.is.null",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" WHERE NOT ("done" IS NULL) LIMIT $1 OFFSET $2) AS selected`,
			expectedArguments: []any{100, 0},
		},
		{
			name:              "order with modifiers, limit and offset",
			rawQuery:          "order=Due Date.desc.nullslast,id&limit=10&offset=20",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" ORDER BY "Due Date" DESC NULLS LAST, "id" LIMIT $1 OFFSET $2) AS selected`,
			expectedArguments: []any{10, 20},
		},
		{
			name:              "limit above max rows",
			rawQuery:          "limit=5000",
			expectedSQL:       `SELECT coalesce(json_agg(selected), '[]'::json)::text FROM (SELECT * FROM "public"."todos" LIMIT $1 OFFSET $2) AS selected`,
			expectedArguments: []any{100, 0},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := query.BuildRead(todos, parameters(t, test.rawQuery), maxRows)

			require.NoError(t, err)
			assert.Equal(t, test.expectedSQL, statement.SQL)
			assert.Equal(t, test.expectedArguments, statement.Arguments)
		})
	}
}

func TestBuildReadRejectsInvalidQueries(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
	}{
		{name: "unknown filter column", rawQuery: "owner=eq.1"},
		{name: "injection in a column name", rawQuery: "id%22%3B%20DROP%20TABLE%20todos%3B%20--=eq.1"},
		{name: "unknown select column", rawQuery: "select=id,secret"},
		{name: "unknown operator", rawQuery: "id=between.1"},
		{name: "filter without operator", rawQuery: "id=1"},
		{name: "unsupported is value", rawQuery: "done=is.maybe"},
		{name: "in without parentheses", rawQuery: "id=in.1,2"},
		{name: "unclosed quote in list", rawQuery: `title=in.("milk)`},
		{name: "unknown order column", rawQuery: "order=secret"},
		{name: "unknown order modifier", rawQuery: "order=id.random"},
		{name: "negative limit", rawQuery: "limit=-1"},
		{name: "non-numeric offset", rawQuery: "offset=ten"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(todos, parameters(t, test.rawQuery), maxRows)

			require.ErrorIs(t, err, query.ErrInvalidQuery)
		})
	}
}

func TestBuildInsertTakesColumnsFromTheBody(t *testing.T) {
	tests := []struct {
		name              string
		rawQuery          string
		body              string
		expectedSQL       string
		expectedArguments []any
	}{
		{
			name:              "single object",
			body:              `{"title":"milk","done":false}`,
			expectedSQL:       `WITH inserted_1 AS (INSERT INTO "public"."todos" ("done", "title") SELECT "done", "title" FROM json_populate_recordset(NULL::"public"."todos", $1::json) RETURNING *) SELECT coalesce(json_agg(inserted), '[]'::json)::text FROM (SELECT * FROM inserted_1) AS inserted`,
			expectedArguments: []any{`[{"done":false,"title":"milk"}]`},
		},
		{
			name:              "rows with the same columns share one insert",
			rawQuery:          "select=id",
			body:              `[{"title":"milk"},{"title":"eggs"}]`,
			expectedSQL:       `WITH inserted_1 AS (INSERT INTO "public"."todos" ("title") SELECT "title" FROM json_populate_recordset(NULL::"public"."todos", $1::json) RETURNING "id") SELECT coalesce(json_agg(inserted), '[]'::json)::text FROM (SELECT * FROM inserted_1) AS inserted`,
			expectedArguments: []any{`[{"title":"milk"},{"title":"eggs"}]`},
		},
		{
			name:              "rows with different columns keep their defaults",
			body:              `[{"title":"milk"},{"title":"eggs","done":true},{"title":"bread"}]`,
			expectedSQL:       `WITH inserted_1 AS (INSERT INTO "public"."todos" ("title") SELECT "title" FROM json_populate_recordset(NULL::"public"."todos", $1::json) RETURNING *), inserted_2 AS (INSERT INTO "public"."todos" ("done", "title") SELECT "done", "title" FROM json_populate_recordset(NULL::"public"."todos", $2::json) RETURNING *) SELECT coalesce(json_agg(inserted), '[]'::json)::text FROM (SELECT * FROM inserted_1 UNION ALL SELECT * FROM inserted_2) AS inserted`,
			expectedArguments: []any{`[{"title":"milk"},{"title":"bread"}]`, `[{"done":true,"title":"eggs"}]`},
		},
		{
			name:        "each empty object uses every default",
			body:        `[{},{}]`,
			expectedSQL: `WITH inserted_1 AS (INSERT INTO "public"."todos" DEFAULT VALUES RETURNING *), inserted_2 AS (INSERT INTO "public"."todos" DEFAULT VALUES RETURNING *) SELECT coalesce(json_agg(inserted), '[]'::json)::text FROM (SELECT * FROM inserted_1 UNION ALL SELECT * FROM inserted_2) AS inserted`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := query.BuildInsert(todos, parameters(t, test.rawQuery), []byte(test.body))

			require.NoError(t, err)
			assert.Equal(t, test.expectedSQL, statement.SQL)
			assert.Equal(t, test.expectedArguments, statement.Arguments)
		})
	}
}

func TestBuildInsertRejectsInvalidBodies(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
		body     string
	}{
		{name: "not JSON", body: `title=milk`},
		{name: "array of scalars", body: `[1,2]`},
		{name: "empty array", body: `[]`},
		{name: "null row", body: `[null]`},
		{name: "unknown column", body: `{"owner":"me"}`},
		{name: "more than 100 column sets", body: "[" + strings.TrimSuffix(strings.Repeat("{},", 101), ",") + "]"},
		{name: "filter on insert", rawQuery: "id=eq.1", body: `{"title":"milk"}`},
		{name: "order on insert", rawQuery: "order=id", body: `{"title":"milk"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildInsert(todos, parameters(t, test.rawQuery), []byte(test.body))

			require.ErrorIs(t, err, query.ErrInvalidQuery)
		})
	}
}

func TestBuildUpdateSetsBodyColumnsOnFilteredRows(t *testing.T) {
	statement, err := query.BuildUpdate(todos, parameters(t, "id=eq.7&select=id,done"), []byte(`{"done":true}`))

	require.NoError(t, err)
	assert.Equal(t,
		`WITH updated AS (UPDATE "public"."todos" SET ("done") = (SELECT "done" FROM json_populate_record(NULL::"public"."todos", $1::json)) WHERE "id" = CAST($2::text AS bigint) RETURNING "id", "done") SELECT coalesce(json_agg(updated), '[]'::json)::text FROM updated`,
		statement.SQL)
	assert.Equal(t, []any{`{"done":true}`, "7"}, statement.Arguments)
}

func TestBuildUpdateRejectsUnsafeOrInvalidRequests(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
		body     string
	}{
		{name: "no filter", rawQuery: "", body: `{"done":true}`},
		{name: "only select, no filter", rawQuery: "select=id", body: `{"done":true}`},
		{name: "array body", rawQuery: "id=eq.1", body: `[{"done":true}]`},
		{name: "empty object", rawQuery: "id=eq.1", body: `{}`},
		{name: "unknown column in body", rawQuery: "id=eq.1", body: `{"owner":"me"}`},
		{name: "limit on update", rawQuery: "id=eq.1&limit=1", body: `{"done":true}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildUpdate(todos, parameters(t, test.rawQuery), []byte(test.body))

			require.ErrorIs(t, err, query.ErrInvalidQuery)
		})
	}
}

func TestBuildDeleteRemovesFilteredRows(t *testing.T) {
	statement, err := query.BuildDelete(todos, parameters(t, "done=is.true"))

	require.NoError(t, err)
	assert.Equal(t,
		`WITH deleted AS (DELETE FROM "public"."todos" WHERE "done" IS TRUE RETURNING *) SELECT coalesce(json_agg(deleted), '[]'::json)::text FROM deleted`,
		statement.SQL)
	assert.Empty(t, statement.Arguments)
}

func TestBuildDeleteRequiresAFilter(t *testing.T) {
	_, err := query.BuildDelete(todos, parameters(t, ""))

	require.ErrorIs(t, err, query.ErrInvalidQuery)
}
