//go:build integration

package postgres_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

// blogFixture has one relationship of each kind, and hides some comments with row-level security.
const blogFixture = `
CREATE TABLE integration.authors (id bigint PRIMARY KEY, name text NOT NULL);
CREATE TABLE integration.posts (id bigint PRIMARY KEY, title text NOT NULL, author_id bigint REFERENCES integration.authors (id));
CREATE TABLE integration.comments (
    id bigint PRIMARY KEY, post_id bigint NOT NULL REFERENCES integration.posts (id), body text NOT NULL, hidden boolean NOT NULL DEFAULT false
);
CREATE TABLE integration.labels (id bigint PRIMARY KEY, name text NOT NULL);
CREATE TABLE integration.post_labels (
    post_id bigint REFERENCES integration.posts (id), label_id bigint REFERENCES integration.labels (id), PRIMARY KEY (post_id, label_id)
);
GRANT SELECT ON integration.authors, integration.posts, integration.comments, integration.labels, integration.post_labels TO authenticated;
GRANT ALL ON integration.authors, integration.posts, integration.comments, integration.labels, integration.post_labels TO service_role;
ALTER TABLE integration.comments ENABLE ROW LEVEL SECURITY;
CREATE POLICY visible_comments ON integration.comments FOR SELECT USING (NOT hidden);

INSERT INTO integration.authors VALUES (1, 'Ada'), (2, 'Bob');
INSERT INTO integration.posts VALUES (1, 'First', 1), (2, 'Second', 2), (3, 'Third', NULL);
INSERT INTO integration.comments VALUES (1, 1, 'nice', false), (2, 1, 'secret', true), (3, 2, 'ok', false);
INSERT INTO integration.labels VALUES (1, 'go'), (2, 'sql');
INSERT INTO integration.post_labels VALUES (1, 1), (1, 2), (2, 2);
`

func TestRelationsAreReadInOneRequestUnderRowLevelSecurity(t *testing.T) {
	client := newClient(t, blogFixture)

	recorder := client.as(tables.RoleAuthenticated, alice)(http.MethodGet,
		"/posts?select=title,author:authors(name),comments(body),labels(name)&order=id&labels.order=name", "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `[
		{"title":"First","author":{"name":"Ada"},"comments":[{"body":"nice"}],"labels":[{"name":"go"},{"name":"sql"}]},
		{"title":"Second","author":{"name":"Bob"},"comments":[{"body":"ok"}],"labels":[{"name":"sql"}]},
		{"title":"Third","author":null,"comments":[],"labels":[]}
	]`, recorder.Body.String())
}

func TestAnInnerRelationKeepsOnlyTheRowsItMatches(t *testing.T) {
	client := newClient(t, blogFixture)
	read := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{"Prefer": "count=exact"})

	recorder := read(http.MethodGet, "/posts?select=title,authors!inner(name)&authors.name=eq.Bob", "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `[{"title":"Second","authors":{"name":"Bob"}}]`, recorder.Body.String())
	assert.Equal(t, "0-0/1", recorder.Header().Get("Content-Range"))
}

func TestRelationsWorkFromEitherSide(t *testing.T) {
	client := newClient(t, blogFixture)

	recorder := client.as(tables.RoleAuthenticated, alice)(http.MethodGet, "/authors?select=name,posts(title,comments(body))&order=id", "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `[
		{"name":"Ada","posts":[{"title":"First","comments":[{"body":"nice"}]}]},
		{"name":"Bob","posts":[{"title":"Second","comments":[{"body":"ok"}]}]}
	]`, recorder.Body.String())
}

func TestWritesSendTheirRowsBackWithTheirRelations(t *testing.T) {
	client := newClient(t, blogFixture)
	write := client.as(tables.RoleServiceRole, "")

	inserted := write(http.MethodPost, "/comments?select=body,posts(title)", `{"id":10,"post_id":2,"body":"new"}`)
	updated := write(http.MethodPatch, "/posts?id=eq.3&select=title,author:authors(name)", `{"title":"Renamed","author_id":1}`)

	assert.Equal(t, http.StatusCreated, inserted.Code, inserted.Body.String())
	assert.JSONEq(t, `[{"body":"new","posts":{"title":"Second"}}]`, inserted.Body.String())
	assert.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	assert.JSONEq(t, `[{"title":"Renamed","author":{"name":"Ada"}}]`, updated.Body.String())
}
