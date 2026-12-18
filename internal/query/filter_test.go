package query_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

var articles = query.Table{
	Schema: "public",
	Name:   "articles",
	Columns: []query.Column{
		{Name: "id", Type: "bigint"},
		{Name: "body", Type: "text"},
		{Name: "document", Type: "tsvector"},
		{Name: "tags", Type: "text[]"},
		{Name: "period", Type: "daterange"},
		{Name: "data", Type: "jsonb"},
		{Name: "settings", Type: "json"},
	},
	PrimaryKey: []string{"id"},
}

// where returns the WHERE clause of a read of articles, and the arguments bound before the
// limit and offset.
func where(t *testing.T, rawQuery string) (string, []any) {
	t.Helper()
	statement, err := query.BuildRead(articles, parameters(t, rawQuery), maxRows, query.Options{})
	require.NoError(t, err)
	_, clause, found := strings.Cut(statement.SQL, " WHERE ")
	require.True(t, found, statement.SQL)
	clause, _, _ = strings.Cut(clause, " LIMIT ")
	return clause, statement.Arguments[:len(statement.Arguments)-2]
}

func TestNewOperatorsTranslateToPostgres(t *testing.T) {
	tests := []struct {
		name              string
		rawQuery          string
		expectedWhere     string
		expectedArguments []any
	}{
		{name: "contains", rawQuery: "tags=cs.{cat,dog}", expectedWhere: `"tags" @> CAST($1::text AS text[])`, expectedArguments: []any{"{cat,dog}"}},
		{name: "contained in", rawQuery: "tags=cd.{cat}", expectedWhere: `"tags" <@ CAST($1::text AS text[])`, expectedArguments: []any{"{cat}"}},
		{name: "overlaps a range", rawQuery: "period=ov.[2026-01-01,2026-02-01)", expectedWhere: `"period" && CAST($1::text AS daterange)`, expectedArguments: []any{"[2026-01-01,2026-02-01)"}},
		{name: "strictly left of", rawQuery: "period=sl.[2026-01-01,2026-02-01)", expectedWhere: `"period" << CAST($1::text AS daterange)`, expectedArguments: []any{"[2026-01-01,2026-02-01)"}},
		{name: "adjacent", rawQuery: "period=adj.[2026-02-01,2026-03-01)", expectedWhere: `"period" -|- CAST($1::text AS daterange)`, expectedArguments: []any{"[2026-02-01,2026-03-01)"}},
		{name: "regular expression", rawQuery: "body=match.^cat", expectedWhere: `"body"::text ~ $1::text`, expectedArguments: []any{"^cat"}},
		{name: "case-insensitive expression", rawQuery: "body=imatch.cat$", expectedWhere: `"body"::text ~* $1::text`, expectedArguments: []any{"cat$"}},
		{name: "distinct from", rawQuery: "id=isdistinct.3", expectedWhere: `"id" IS DISTINCT FROM CAST($1::text AS bigint)`, expectedArguments: []any{"3"}},
		{name: "full text on text", rawQuery: "body=fts.cat%26dog", expectedWhere: `to_tsvector("body"::text) @@ to_tsquery($1::text)`, expectedArguments: []any{"cat&dog"}},
		{name: "full text on a tsvector", rawQuery: "document=plfts.black cat", expectedWhere: `"document" @@ plainto_tsquery($1::text)`, expectedArguments: []any{"black cat"}},
		{
			name: "web search with a configuration", rawQuery: "body=wfts(french).chat noir",
			expectedWhere:     `to_tsvector($1::text::regconfig, "body"::text) @@ websearch_to_tsquery($1::text::regconfig, $2::text)`,
			expectedArguments: []any{"french", "chat noir"},
		},
		{name: "equal to any", rawQuery: "id=eq(any).{1,2}", expectedWhere: `"id" = ANY(CAST($1::text AS bigint[]))`, expectedArguments: []any{"{1,2}"}},
		{name: "like all", rawQuery: "body=like(all).{*cat*,*dog*}", expectedWhere: `"body"::text LIKE ALL(CAST($1::text AS text[]))`, expectedArguments: []any{"{%cat%,%dog%}"}},
		{name: "negated", rawQuery: "tags=not.ov.{cat}", expectedWhere: `NOT ("tags" && CAST($1::text AS text[]))`, expectedArguments: []any{"{cat}"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clause, arguments := where(t, test.rawQuery)

			assert.Equal(t, test.expectedWhere, clause)
			assert.Equal(t, test.expectedArguments, arguments)
		})
	}
}

func TestOnlyUnescapedStarsAreWildcards(t *testing.T) {
	tests := []struct {
		name, value, expected string
	}{
		{name: "star", value: "a*b", expected: "a%b"},
		{name: "escaped star", value: `*\**`, expected: "%*%"},
		{name: "percent and underscore", value: "100%_", expected: `100\%\_`},
		{name: "escaped backslash before a star", value: `a\\*`, expected: `a\\%`},
		{name: "backslash before another character", value: `C:\dir\_`, expected: `C:\\dir\\\_`},
		{name: "final backslash", value: `a\`, expected: `a\\`},
		{name: "accents", value: "é*", expected: "é%"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clause, arguments := where(t, "body=like."+url.QueryEscape(test.value))

			assert.Equal(t, `"body"::text LIKE $1::text ESCAPE '\'`, clause)
			assert.Equal(t, []any{test.expected}, arguments)
		})
	}
}

func TestPatternsOfAListFollowTheSameRules(t *testing.T) {
	// A backslash is doubled in a Postgres array: `{"\\*"}` holds the pattern `\*`.
	tests := []struct {
		name, value, expected string
	}{
		{name: "stars, quoted or not", value: `{a*,"b,*"}`, expected: `{a%,"b,%"}`},
		{name: "escaped star", value: `{"*\\**",\\*}`, expected: `{"%*%",*}`},
		{name: "percent and underscore", value: `{100%,"a_c"}`, expected: `{100\\%,"a\\_c"}`},
		{name: "escaped backslash", value: `{"a\\\\*"}`, expected: `{"a\\\\%"}`},
		{name: "backslash at the end of an element", value: `{"a\\",*}`, expected: `{"a\\\\",%}`},
		{name: "quote, comma and brace escaped for the array", value: `{"say \"hi\"",a\,b\}}`, expected: `{"say \"hi\"",a\,b\}}`},
		{name: "null and spaces", value: `{ NULL , a }`, expected: `{ NULL , a }`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clause, arguments := where(t, "body=ilike(any)."+url.QueryEscape(test.value))

			assert.Equal(t, `"body"::text ILIKE ANY(CAST($1::text AS text[]))`, clause)
			assert.Equal(t, []any{test.expected}, arguments)
		})
	}
}

func TestJSONPathsCanBeFiltered(t *testing.T) {
	tests := []struct {
		name              string
		rawQuery          string
		expectedWhere     string
		expectedArguments []any
	}{
		{name: "as text", rawQuery: "data->>name=eq.cat", expectedWhere: `"data"->>'name' = CAST($1::text AS text)`, expectedArguments: []any{"cat"}},
		{name: "as jsonb", rawQuery: "data->age=gt.3", expectedWhere: `("data"->'age')::jsonb > CAST($1::text AS jsonb)`, expectedArguments: []any{"3"}},
		{name: "through an array", rawQuery: "data->items->0->>sku=eq.A1", expectedWhere: `"data"->'items'->0->>'sku' = CAST($1::text AS text)`, expectedArguments: []any{"A1"}},
		{name: "in a json column", rawQuery: "settings->theme=eq.\"dark\"", expectedWhere: `("settings"->'theme')::jsonb = CAST($1::text AS jsonb)`, expectedArguments: []any{`"dark"`}},
		{name: "a quote in a key", rawQuery: "data->>it's=eq.x", expectedWhere: `"data"->>'it''s' = CAST($1::text AS text)`, expectedArguments: []any{"x"}},
		{name: "inside or", rawQuery: "or=(data->>name.eq.cat,id.eq.1)", expectedWhere: `("data"->>'name' = CAST($1::text AS text) OR "id" = CAST($2::text AS bigint))`, expectedArguments: []any{"cat", "1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clause, arguments := where(t, test.rawQuery)

			assert.Equal(t, test.expectedWhere, clause)
			assert.Equal(t, test.expectedArguments, arguments)
		})
	}
}

func TestInvalidOperatorsAndPathsAreRefused(t *testing.T) {
	tests := []struct {
		name           string
		rawQuery       string
		expectedReason string
	}{
		{name: "quantifier on containment", rawQuery: "tags=cs(any).{a}", expectedReason: query.ReasonUnknownOperator},
		{name: "unknown quantifier", rawQuery: "id=eq(some).{1}", expectedReason: query.ReasonUnknownQuantifier},
		{name: "quantified list without braces", rawQuery: "id=eq(any).(1,2)", expectedReason: query.ReasonMalformedList},
		{name: "path on a text column", rawQuery: "body->>name=eq.x", expectedReason: query.ReasonMalformedJSONPath},
		{name: "step after a text step", rawQuery: "data->>a->b=eq.x", expectedReason: query.ReasonMalformedJSONPath},
		{name: "empty step", rawQuery: "data->=eq.x", expectedReason: query.ReasonMalformedJSONPath},
		{name: "path on an unknown column", rawQuery: "missing->a=eq.x", expectedReason: query.ReasonUnknownColumn},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(articles, parameters(t, test.rawQuery), maxRows, query.Options{})

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expectedReason, queryError.Reason)
		})
	}
}

// selected returns the select list of a read of articles.
func selected(t *testing.T, rawQuery string) string {
	t.Helper()
	statement, err := query.BuildRead(articles, parameters(t, rawQuery), maxRows, query.Options{})
	require.NoError(t, err)
	_, list, found := strings.Cut(statement.SQL, "(SELECT ")
	require.True(t, found, statement.SQL)
	list, _, _ = strings.Cut(list, ` FROM "public"."articles"`)
	return list
}

func TestJSONPathsAndCastsCanBeSelected(t *testing.T) {
	tests := []struct {
		name         string
		rawQuery     string
		expectedList string
	}{
		{name: "path under its last key", rawQuery: "select=id,data->>name", expectedList: `"id", "data"->>'name' AS "name"`},
		{name: "path under an alias", rawQuery: "select=pet:data->>name", expectedList: `"data"->>'name' AS "pet"`},
		{name: "cast keeps the column name", rawQuery: "select=id::text", expectedList: `CAST("id" AS text) AS "id"`},
		{name: "cast of a path", rawQuery: "select=data->>age::int", expectedList: `CAST("data"->>'age' AS int) AS "age"`},
		{name: "cast to an array of a two-word type", rawQuery: "select=tags::character varying[]", expectedList: `CAST("tags" AS character varying[]) AS "tags"`},
		{name: "alias and cast", rawQuery: "select=years:data->>age::int", expectedList: `CAST("data"->>'age' AS int) AS "years"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expectedList, selected(t, test.rawQuery))
		})
	}
}

func TestReadsCanBeOrderedByAJSONPath(t *testing.T) {
	statement, err := query.BuildRead(articles, parameters(t, "order=data->>name.desc,id"), maxRows, query.Options{})

	require.NoError(t, err)
	assert.Contains(t, statement.SQL, ` ORDER BY "public"."articles"."data"->>'name' DESC, "public"."articles"."id" LIMIT`)
}

func TestBadCastsAndPathsPointAtTheirPlace(t *testing.T) {
	tests := []struct {
		name             string
		rawQuery         string
		expectedReason   string
		expectedPosition int
	}{
		{name: "cast to something other than a type name", rawQuery: "select=id,id::text%3Bdrop", expectedReason: query.ReasonMalformedSelect, expectedPosition: 8},
		{name: "path on a text column in select", rawQuery: "select=id,body->>x", expectedReason: query.ReasonMalformedJSONPath, expectedPosition: 8},
		{name: "unknown column in a path in order", rawQuery: "order=id,missing->x", expectedReason: query.ReasonUnknownColumn, expectedPosition: 4},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(articles, parameters(t, test.rawQuery), maxRows, query.Options{})

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expectedReason, queryError.Reason)
			assert.Equal(t, test.expectedPosition, queryError.Position)
		})
	}
}
