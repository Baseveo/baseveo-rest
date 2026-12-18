//go:build integration

package postgres_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

const articlesFixture = `
CREATE TABLE integration.articles (
    id bigint PRIMARY KEY,
    body text NOT NULL,
    tags text[] NOT NULL,
    period daterange NOT NULL,
    data jsonb NOT NULL
);
GRANT SELECT ON integration.articles TO anon;
INSERT INTO integration.articles VALUES
    (1, 'The black cat sleeps', '{cat,pet}', '[2026-01-01,2026-02-01)', '{"name": "Tom", "age": 3, "items": [{"sku": "A1"}]}'),
    (2, 'A dog runs in the park', '{dog,pet}', '[2026-02-01,2026-03-01)', '{"name": "Rex", "age": 5, "items": []}'),
    (3, 'Le chat noir dort', '{cat}', '[2026-03-01,2026-04-01)', '{"name": "Minou", "age": 1, "items": []}');
`

func TestNewOperatorsSelectTheExpectedRows(t *testing.T) {
	tests := []struct {
		name        string
		filter      string
		expectedIDs []string
	}{
		{name: "array contains", filter: "tags=cs.{cat,pet}", expectedIDs: []string{"1"}},
		{name: "array overlaps", filter: "tags=ov.{dog,cat}", expectedIDs: []string{"1", "2", "3"}},
		{name: "array contained in", filter: "tags=cd.{cat,pet,fish}", expectedIDs: []string{"1", "3"}},
		{name: "range overlaps", filter: "period=ov.[2026-01-15,2026-02-15)", expectedIDs: []string{"1", "2"}},
		{name: "range strictly right of", filter: "period=sr.[2026-01-01,2026-02-01)", expectedIDs: []string{"2", "3"}},
		{name: "range adjacent", filter: "period=adj.[2026-02-01,2026-03-01)", expectedIDs: []string{"1", "3"}},
		{name: "jsonb contains", filter: `data=cs.{"name":"Rex"}`, expectedIDs: []string{"2"}},
		{name: "full text", filter: "body=fts.cat", expectedIDs: []string{"1"}},
		{name: "web search in French", filter: "body=wfts(french).chat noir", expectedIDs: []string{"3"}},
		{name: "phrase", filter: "body=phfts(english).black cat", expectedIDs: []string{"1"}},
		{name: "regular expression", filter: "body=imatch.^(the|le) ", expectedIDs: []string{"1", "3"}},
		{name: "distinct from", filter: "id=isdistinct.1", expectedIDs: []string{"2", "3"}},
		{name: "equal to any", filter: "id=eq(any).{1,3}", expectedIDs: []string{"1", "3"}},
		{name: "like all", filter: "body=ilike(all).{*cat*,*black*}", expectedIDs: []string{"1"}},
		{name: "JSON path as text", filter: "data->>name=eq.Rex", expectedIDs: []string{"2"}},
		{name: "JSON path as number", filter: "data->age=gte.3", expectedIDs: []string{"1", "2"}},
		{name: "JSON path through an array", filter: "data->items->0->>sku=eq.A1", expectedIDs: []string{"1"}},
		{name: "JSON path in or", filter: "or=(data->>name.eq.Tom,data->>name.eq.Minou)", expectedIDs: []string{"1", "3"}},
	}
	client := newClient(t, articlesFixture)
	read := client.as(tables.RoleAnon, "")

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			name, value, _ := cut(test.filter)

			recorder := read(http.MethodGet, "/articles?select=id&order=id&"+url.QueryEscape(name)+"="+url.QueryEscape(value), "")

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			// The key is a bigint, which the service writes as a string.
			var ids []string
			for _, row := range rows(t, recorder) {
				ids = append(ids, row["id"].(string))
			}
			assert.Equal(t, test.expectedIDs, ids)
		})
	}
}

func TestSpecialCharactersOfAValueCanBeMatched(t *testing.T) {
	const fixture = `
CREATE TABLE integration.labels (id bigint PRIMARY KEY, title text NOT NULL);
GRANT SELECT ON integration.labels TO anon;
CREATE FUNCTION integration.all_labels() RETURNS SETOF integration.labels LANGUAGE sql STABLE AS 'SELECT * FROM integration.labels';
GRANT EXECUTE ON FUNCTION integration.all_labels() TO anon;
INSERT INTO integration.labels VALUES
    (1, 'say "hi"'), (2, 'plain'), (3, 'a*b'), (4, '100%'), (5, '1000'), (6, 'a_c'), (7, 'abc'), (8, 'a\b'), (9, 'a "b"');
`
	tests := []struct {
		name        string
		filter      string
		expectedIDs []string
	}{
		{name: "quotes in a list", filter: `title=in.("say \"hi\"",plain)`, expectedIDs: []string{"1", "2"}},
		{name: "backslash in a list", filter: `title=in.("a\\b")`, expectedIDs: []string{"8"}},
		{name: "quotes in a group", filter: `or=(title.eq."a \"b\"",title.eq.plain)`, expectedIDs: []string{"2", "9"}},
		{name: "literal star", filter: `title=like.*\**`, expectedIDs: []string{"3"}},
		{name: "literal percent", filter: "title=like.100%", expectedIDs: []string{"4"}},
		{name: "literal underscore", filter: "title=ilike.A_C", expectedIDs: []string{"6"}},
		{name: "literal backslash", filter: `title=like.a\\*`, expectedIDs: []string{"8"}},
		{name: "any of a list", filter: `title=like(any).{"*\\**",100%}`, expectedIDs: []string{"3", "4"}},
		{name: "all of a list", filter: `title=like(all).{a*,*_*}`, expectedIDs: []string{"6"}},
		{name: "any of a list, without case", filter: `title=ilike(any).{A_C,"SAY \"HI\""}`, expectedIDs: []string{"1", "6"}},
		{name: "all of a list, without case", filter: `title=ilike(all).{"A\\\\*",*B}`, expectedIDs: []string{"8"}},
	}
	read := newClient(t, fixture).as(tables.RoleAnon, "")

	for _, relation := range []string{"/labels", "/rpc/all_labels"} {
		for _, test := range tests {
			t.Run(relation+" "+test.name, func(t *testing.T) {
				name, value, _ := cut(test.filter)

				recorder := read(http.MethodGet, relation+"?select=id&order=id&"+name+"="+url.QueryEscape(value), "")

				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				// The key is a bigint, which the service writes as a string.
				var ids []string
				for _, row := range rows(t, recorder) {
					ids = append(ids, row["id"].(string))
				}
				assert.Equal(t, test.expectedIDs, ids)
			})
		}
	}
}

func TestAnUnknownSearchConfigurationIsTheCallersMistake(t *testing.T) {
	client := newClient(t, articlesFixture)

	recorder := client.as(tables.RoleAnon, "")(http.MethodGet, "/articles?body=fts(klingon).cat", "")

	assert.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), `"error":"invalid_input"`)
}

// cut splits "name=value" at its first equal sign.
func cut(filter string) (string, string, bool) {
	for index := range len(filter) {
		if filter[index] == '=' {
			return filter[:index], filter[index+1:], true
		}
	}
	return filter, "", false
}

func TestJSONPathsAndCastsShapeTheRows(t *testing.T) {
	client := newClient(t, articlesFixture)

	recorder := client.as(tables.RoleAnon, "")(http.MethodGet, "/articles?select=id::text,pet:data->>name,data->age::int,data->items->0&order=data->age.desc&limit=2", "")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `[
		{"id": "2", "pet": "Rex", "age": 5, "0": null},
		{"id": "1", "pet": "Tom", "age": 3, "0": {"sku": "A1"}}
	]`, recorder.Body.String())
}

func TestAnUnknownCastTypeIsTheCallersMistake(t *testing.T) {
	client := newClient(t, articlesFixture)

	recorder := client.as(tables.RoleAnon, "")(http.MethodGet, "/articles?select=id::nosuchtype", "")

	assert.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
}
