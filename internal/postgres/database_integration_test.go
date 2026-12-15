//go:build integration

package postgres_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/callerrole"
	"github.com/baseveo/baseveo-rest/internal/postgres"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// These tests need a disposable database and a superuser: they create roles and drop schemas.
const databaseURLVariable = "BASEVEO_REST_TEST_DATABASE_URL"

const (
	alice = "11111111-1111-1111-1111-111111111111"
	bob   = "22222222-2222-2222-2222-222222222222"
)

const fixtureSchema = `
DROP SCHEMA IF EXISTS integration CASCADE;
CREATE SCHEMA integration;
GRANT USAGE ON SCHEMA integration TO anon, authenticated, service_role;

CREATE TABLE integration.todos (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner uuid NOT NULL DEFAULT baseveo.user_id(),
    title text NOT NULL,
    done boolean NOT NULL DEFAULT false,
    priority integer
);
ALTER TABLE integration.todos ENABLE ROW LEVEL SECURITY;
GRANT SELECT, INSERT, UPDATE, DELETE ON integration.todos TO authenticated, service_role;
CREATE POLICY own_todos ON integration.todos
    USING (owner = baseveo.user_id())
    WITH CHECK (owner = baseveo.user_id());

CREATE TABLE integration.tags (name text PRIMARY KEY);
GRANT SELECT ON integration.tags TO anon;
GRANT ALL ON integration.tags TO service_role;

-- A second exposed schema, with a table of the same name as one of the first.
DROP SCHEMA IF EXISTS integration_other CASCADE;
CREATE SCHEMA integration_other;
GRANT USAGE ON SCHEMA integration_other TO anon, authenticated, service_role;
CREATE TABLE integration_other.todos (id int PRIMARY KEY, label text NOT NULL);
INSERT INTO integration_other.todos VALUES (1, 'from the other schema');
GRANT SELECT, INSERT ON integration_other.todos TO anon;
CREATE FUNCTION integration_other.where_am_i() RETURNS text LANGUAGE sql AS $$ SELECT 'other' $$;
GRANT EXECUTE ON FUNCTION integration_other.where_am_i TO anon;
`

type client struct {
	t      *testing.T
	router http.Handler
}

// newClient recreates the integration schema, then runs extraFixtures in order.
func newClient(t *testing.T, extraFixtures ...string) client {
	t.Helper()
	databaseURL := os.Getenv(databaseURLVariable)
	if databaseURL == "" {
		t.Skipf("%s is not set", databaseURLVariable)
	}
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	require.NoError(t, postgres.Migrate(t.Context(), pool))
	for _, fixture := range append([]string{fixtureSchema}, extraFixtures...) {
		_, err = pool.Exec(t.Context(), fixture)
		require.NoError(t, err)
	}

	router := tables.NewHandler(postgres.NewDatabase(loginPool(t, pool), 2*time.Second), []string{"integration", "integration_other"}, 100).Routes()
	return client{t: t, router: router}
}

const (
	testLoginRole     = "rest_tests_login"
	testLoginPassword = "rest-tests-login-password"
)

// loginPool connects as a login role that can reach nothing but the three request roles, as
// the service does in production, after creating it with the superuser pool.
func loginPool(t *testing.T, superuserPool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	_, err := superuserPool.Exec(t.Context(), `
		DO $$
		BEGIN
			IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+testLoginRole+`') THEN
				CREATE ROLE `+testLoginRole+` LOGIN NOINHERIT PASSWORD '`+testLoginPassword+`';
			END IF;
		END
		$$;
		GRANT anon, authenticated, service_role TO `+testLoginRole)
	require.NoError(t, err)

	settings := superuserPool.Config().Copy()
	settings.ConnConfig.User = testLoginRole
	settings.ConnConfig.Password = testLoginPassword
	pool, err := pgxpool.NewWithConfig(t.Context(), settings)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, callerrole.CheckLoginRole(t.Context(), pool))
	return pool
}

func (client client) as(role, userID string) func(method, target, body string) *httptest.ResponseRecorder {
	return client.withHeaders(role, userID, nil)
}

// withHeaders is as, with headers added to every request.
func (client client) withHeaders(role, userID string, headers map[string]string) func(method, target, body string) *httptest.ResponseRecorder {
	return func(method, target, body string) *httptest.ResponseRecorder {
		client.t.Helper()
		request := httptest.NewRequestWithContext(client.t.Context(), method, target, strings.NewReader(body))
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		request.Header.Set(tables.RoleHeader, role)
		if userID != "" {
			request.Header.Set(tables.UserIDHeader, userID)
		}
		recorder := httptest.NewRecorder()
		client.router.ServeHTTP(recorder, request)
		return recorder
	}
}

func rows(t *testing.T, recorder *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var decoded []map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded), recorder.Body.String())
	return decoded
}

func titles(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()
	var result []string
	for _, row := range rows(t, recorder) {
		result = append(result, row["title"].(string))
	}
	return result
}

func TestMigrateCanRunTwice(t *testing.T) {
	newClient(t)
	databaseURL := os.Getenv(databaseURLVariable)
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	err = postgres.Migrate(t.Context(), pool)

	require.NoError(t, err)
}

func TestInsertedRowBelongsToTheSignedInUser(t *testing.T) {
	asAlice := newClient(t).as("authenticated", alice)

	recorder := asAlice(http.MethodPost, "/todos", `{"title":"milk"}`)

	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
	inserted := rows(t, recorder)
	require.Len(t, inserted, 1)
	assert.Equal(t, alice, inserted[0]["owner"])
	assert.Equal(t, false, inserted[0]["done"])
}

func TestUsersOnlySeeTheirOwnRows(t *testing.T) {
	client := newClient(t)
	asAlice, asBob := client.as("authenticated", alice), client.as("authenticated", bob)
	require.Equal(t, http.StatusCreated, asAlice(http.MethodPost, "/todos", `[{"title":"milk"},{"title":"eggs"}]`).Code)
	require.Equal(t, http.StatusCreated, asBob(http.MethodPost, "/todos", `{"title":"bread"}`).Code)

	aliceSees := asAlice(http.MethodGet, "/todos?order=title", "")
	bobSees := asBob(http.MethodGet, "/todos", "")
	serviceSees := client.as("service_role", "")(http.MethodGet, "/todos", "")

	assert.Equal(t, []string{"eggs", "milk"}, titles(t, aliceSees))
	assert.Equal(t, []string{"bread"}, titles(t, bobSees))
	assert.Len(t, rows(t, serviceSees), 3)
}

func TestUsersCannotWriteRowsForSomeoneElse(t *testing.T) {
	asBob := newClient(t).as("authenticated", bob)

	recorder := asBob(http.MethodPost, "/todos", `{"title":"forged","owner":"`+alice+`"}`)

	assert.Equal(t, http.StatusForbidden, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "row-level security")
}

func TestUsersCannotChangeOrDeleteRowsOfOthers(t *testing.T) {
	client := newClient(t)
	asAlice, asBob := client.as("authenticated", alice), client.as("authenticated", bob)
	require.Equal(t, http.StatusCreated, asAlice(http.MethodPost, "/todos", `{"title":"milk"}`).Code)

	updated := asBob(http.MethodPatch, "/todos?title=eq.milk", `{"done":true}`)
	deleted := asBob(http.MethodDelete, "/todos?title=eq.milk", "")
	stillThere := asAlice(http.MethodGet, "/todos?done=is.false", "")

	assert.JSONEq(t, `[]`, updated.Body.String())
	assert.JSONEq(t, `[]`, deleted.Body.String())
	assert.Equal(t, []string{"milk"}, titles(t, stillThere))
}

func TestAnonymousCallersOnlyReachWhatWasGrantedToThem(t *testing.T) {
	asAnon := newClient(t).as("anon", "")

	todos := asAnon(http.MethodGet, "/todos", "")
	tags := asAnon(http.MethodGet, "/tags", "")
	insertTag := asAnon(http.MethodPost, "/tags", `{"name":"home"}`)

	assert.Equal(t, http.StatusForbidden, todos.Code)
	assert.Equal(t, http.StatusOK, tags.Code)
	assert.Equal(t, http.StatusForbidden, insertTag.Code)
}

func TestFiltersAreTypedByColumn(t *testing.T) {
	asAlice := newClient(t).as("authenticated", alice)
	require.Equal(t, http.StatusCreated, asAlice(http.MethodPost, "/todos",
		`[{"title":"milk","priority":1},{"title":"eggs","priority":3},{"title":"Oat milk","priority":5,"done":true},{"title":"bread"}]`).Code)
	tests := []struct {
		name           string
		target         string
		expectedTitles []string
	}{
		{name: "integer comparison", target: "/todos?priority=gte.3&order=priority", expectedTitles: []string{"eggs", "Oat milk"}},
		{name: "boolean", target: "/todos?done=is.true", expectedTitles: []string{"Oat milk"}},
		{name: "null", target: "/todos?priority=is.null", expectedTitles: []string{"bread"}},
		{name: "case-insensitive pattern", target: "/todos?title=ilike.*milk*&order=title", expectedTitles: []string{"milk", "Oat milk"}},
		{name: "in list", target: "/todos?priority=in.(1,5)&order=priority.desc", expectedTitles: []string{"Oat milk", "milk"}},
		{name: "negation", target: "/todos?title=not.like.*milk*&order=title", expectedTitles: []string{"bread", "eggs"}},
		{name: "limit and offset", target: "/todos?order=title&limit=2&offset=1", expectedTitles: []string{"eggs", "milk"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAlice(http.MethodGet, test.target, "")

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, test.expectedTitles, titles(t, recorder))
		})
	}
}

func TestUpdateAndDeleteAffectOnlyFilteredRows(t *testing.T) {
	asAlice := newClient(t).as("authenticated", alice)
	require.Equal(t, http.StatusCreated, asAlice(http.MethodPost, "/todos", `[{"title":"milk"},{"title":"eggs"}]`).Code)

	updated := asAlice(http.MethodPatch, "/todos?title=eq.milk&select=title,done", `{"done":true}`)
	deleted := asAlice(http.MethodDelete, "/todos?title=eq.eggs&select=title", "")
	remaining := asAlice(http.MethodGet, "/todos?select=title,done", "")

	assert.JSONEq(t, `[{"title":"milk","done":true}]`, updated.Body.String())
	assert.JSONEq(t, `[{"title":"eggs"}]`, deleted.Body.String())
	assert.JSONEq(t, `[{"title":"milk","done":true}]`, remaining.Body.String())
}

func TestDatabaseRefusalsBecomeClientErrors(t *testing.T) {
	client := newClient(t)
	asAlice, asService := client.as("authenticated", alice), client.as("service_role", "")
	require.Equal(t, http.StatusCreated, asService(http.MethodPost, "/tags", `{"name":"home"}`).Code)
	tests := []struct {
		name           string
		call           func() *httptest.ResponseRecorder
		expectedStatus int
	}{
		{name: "value of the wrong type", call: func() *httptest.ResponseRecorder { return asAlice(http.MethodGet, "/todos?priority=eq.high", "") }, expectedStatus: http.StatusBadRequest},
		{name: "missing required column", call: func() *httptest.ResponseRecorder { return asAlice(http.MethodPost, "/todos", `{"done":true}`) }, expectedStatus: http.StatusBadRequest},
		{name: "generated column", call: func() *httptest.ResponseRecorder { return asAlice(http.MethodPost, "/todos", `{"id":5,"title":"x"}`) }, expectedStatus: http.StatusBadRequest},
		{name: "duplicate key", call: func() *httptest.ResponseRecorder { return asService(http.MethodPost, "/tags", `{"name":"home"}`) }, expectedStatus: http.StatusConflict},
		{name: "unknown table", call: func() *httptest.ResponseRecorder { return asAlice(http.MethodGet, "/schema_migrations", "") }, expectedStatus: http.StatusNotFound},
		{name: "quoted table name", call: func() *httptest.ResponseRecorder { return asAlice(http.MethodGet, `/todos%22%3B`, "") }, expectedStatus: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := test.call()

			assert.Equal(t, test.expectedStatus, recorder.Code, recorder.Body.String())
		})
	}
}

func TestSlowQueriesAreCancelled(t *testing.T) {
	client := newClient(t)
	databaseURL := os.Getenv(databaseURLVariable)
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), `
		CREATE VIEW integration.slow AS SELECT pg_sleep(5)::text AS slept;
		GRANT SELECT ON integration.slow TO service_role;`)
	require.NoError(t, err)

	recorder := client.as("service_role", "")(http.MethodGet, "/slow", "")

	assert.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
}
