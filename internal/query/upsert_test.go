package query_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

var merge = query.Options{Resolution: query.ResolutionMerge}

func TestAnUpsertUpdatesTheColumnsItSends(t *testing.T) {
	statement, err := query.BuildInsert(todos, parameters(t, ""), []byte(`{"id":1,"title":"milk"}`), merge)

	require.NoError(t, err)
	assert.Equal(t,
		`WITH inserted_1 AS (INSERT INTO "public"."todos" ("id", "title") SELECT "id", "title" FROM json_populate_recordset(NULL::"public"."todos", $1::json) `+
			`ON CONFLICT ("id") DO UPDATE SET ("id", "title") = ROW(EXCLUDED."id", EXCLUDED."title") RETURNING *) `+
			`SELECT coalesce(json_agg(inserted), '[]'::json)::text, count(*) FROM (SELECT * FROM inserted_1) AS inserted`,
		statement.SQL)
}

func TestAnUpsertCanIgnoreExistingRowsOnOtherUniqueColumns(t *testing.T) {
	statement, err := query.BuildInsert(todos, parameters(t, "on_conflict=title"), []byte(`{"title":"milk"}`),
		query.Options{Resolution: query.ResolutionIgnore, Minimal: true})

	require.NoError(t, err)
	assert.Equal(t,
		`WITH inserted_1 AS (INSERT INTO "public"."todos" ("title") SELECT "title" FROM json_populate_recordset(NULL::"public"."todos", $1::json) `+
			`ON CONFLICT ("title") DO NOTHING) SELECT NULL::text, 0::bigint`,
		statement.SQL)
}

func TestPutReplacesTheRowNamedByItsKey(t *testing.T) {
	statement, err := query.BuildPut(todos, parameters(t, "id=eq.7"),
		[]byte(`{"id":7,"title":"milk","done":false,"Due Date":null}`), query.Options{})

	require.NoError(t, err)
	assert.Equal(t,
		`WITH upserted AS (INSERT INTO "public"."todos" ("Due Date", "done", "id", "title") `+
			`SELECT "Due Date", "done", "id", "title" FROM json_populate_record(NULL::"public"."todos", $1::json) `+
			`ON CONFLICT ("id") DO UPDATE SET ("Due Date", "done", "id", "title") = ROW(EXCLUDED."Due Date", EXCLUDED."done", EXCLUDED."id", EXCLUDED."title") `+
			`RETURNING *) SELECT coalesce(json_agg(upserted), '[]'::json)::text, count(*) FROM upserted`,
		statement.SQL)
}

func TestUpsertsAndPutsSayWhatIsWrong(t *testing.T) {
	keyless := query.Table{Schema: "public", Name: "log", Columns: []query.Column{{Name: "line", Type: "text"}}}
	fullRow := `{"id":7,"title":"milk","done":false,"Due Date":null}`
	tests := []struct {
		name     string
		build    func() (query.Statement, error)
		expected query.Error
	}{
		{
			name: "unknown conflict column",
			build: func() (query.Statement, error) {
				return query.BuildInsert(todos, parameters(t, "on_conflict=id,titel"), []byte(`{"title":"x"}`), merge)
			},
			expected: query.Error{
				Reason: query.ReasonUnknownColumn, Message: `unknown column "titel" in on_conflict`, Parameter: "on_conflict", Position: 4,
				Suggestion: "title",
			},
		},
		{
			name: "conflict columns without a resolution",
			build: func() (query.Statement, error) {
				return query.BuildInsert(todos, parameters(t, "on_conflict=id"), []byte(`{"title":"x"}`), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonOnConflictWithoutResolution, Parameter: "on_conflict",
				Message: "on_conflict only applies to an upsert: send Prefer: resolution=merge-duplicates or resolution=ignore-duplicates",
			},
		},
		{
			name: "upsert on a table without a primary key",
			build: func() (query.Statement, error) {
				return query.BuildInsert(keyless, parameters(t, ""), []byte(`{"line":"x"}`), merge)
			},
			expected: query.Error{
				Reason: query.ReasonMissingConflictTarget, Parameter: "on_conflict",
				Message: `table "log" has no primary key: name its unique columns with on_conflict`,
			},
		},
		{
			name: "put on a table without a primary key",
			build: func() (query.Statement, error) {
				return query.BuildPut(keyless, parameters(t, "line=eq.x"), []byte(`{"line":"x"}`), query.Options{})
			},
			expected: query.Error{Reason: query.ReasonMissingPrimaryKey, Message: `PUT needs a primary key, and table "log" has none: use POST or PATCH`},
		},
		{
			name: "put filtered on another column",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, "title=eq.milk"), []byte(fullRow), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonInvalidPutFilter, Parameter: "title", Expected: []string{"id"},
				Message: "PUT names its row with one eq filter on each primary key column, and nothing else",
			},
		},
		{
			name: "put filtered with another operator",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, "id=gte.7"), []byte(fullRow), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonInvalidPutFilter, Parameter: "id", Expected: []string{"id"},
				Message: "PUT names its row with one eq filter on each primary key column, and nothing else",
			},
		},
		{
			name: "put without a filter",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, ""), []byte(fullRow), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonInvalidPutFilter, Parameter: "id", Expected: []string{"id"},
				Message: "PUT names its row with one eq filter on each primary key column, and nothing else",
			},
		},
		{
			name: "put of part of a row",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, "id=eq.7"), []byte(`{"id":7,"title":"milk"}`), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonIncompleteRow, Parameter: query.BodyParameter, Expected: []string{"Due Date", "done"},
				Message: "PUT replaces the whole row: the body must set every column",
			},
		},
		{
			name: "put whose body names another row",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, "id=eq.7"), []byte(`{"id":8,"title":"milk","done":false,"Due Date":null}`), query.Options{})
			},
			expected: query.Error{
				Reason: query.ReasonPrimaryKeyMismatch, Parameter: query.BodyParameter,
				Message: `column "id" is 8 in the body but 7 in the filter`,
			},
		},
		{
			name: "put of several rows",
			build: func() (query.Statement, error) {
				return query.BuildPut(todos, parameters(t, "id=eq.7"), []byte(`[`+fullRow+`]`), query.Options{})
			},
			expected: query.Error{Reason: query.ReasonInvalidBody, Parameter: query.BodyParameter, Message: "the body must be a single JSON object"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.build()

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
		})
	}
}

func TestAPutBodyMayWriteTheKeyAsAString(t *testing.T) {
	_, err := query.BuildPut(todos, parameters(t, "id=eq.7"), []byte(`{"id":"7","title":"milk","done":false,"Due Date":null}`), query.Options{})

	require.NoError(t, err)
}
