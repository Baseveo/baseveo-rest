//go:build integration

package postgres_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

// messagesFixture is a table anon may write to but not read, like a contact form.
const messagesFixture = `
CREATE TABLE integration.messages (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, body text NOT NULL);
GRANT INSERT ON integration.messages TO anon;
GRANT ALL ON integration.messages TO service_role;
`

func TestCountsOnlyTheRowsTheCallerCanSee(t *testing.T) {
	client := newClient(t)
	for _, title := range []string{"a", "b", "c"} {
		require.Equal(t, http.StatusCreated, client.as(tables.RoleAuthenticated, alice)(http.MethodPost, "/todos", `{"title":"`+title+`"}`).Code)
	}
	for _, title := range []string{"d", "e"} {
		require.Equal(t, http.StatusCreated, client.as(tables.RoleAuthenticated, bob)(http.MethodPost, "/todos", `{"title":"`+title+`"}`).Code)
	}
	tests := []struct {
		prefer string
	}{
		{prefer: "count=exact"},
		{prefer: "count=estimated"},
	}
	for _, test := range tests {
		t.Run(test.prefer, func(t *testing.T) {
			read := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{"Prefer": test.prefer})

			recorder := read(http.MethodGet, "/todos?order=id&limit=2", "")

			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, "0-1/3", recorder.Header().Get("Content-Range"))
		})
	}
}

func TestAPlannedCountIsANumber(t *testing.T) {
	client := newClient(t)
	read := client.withHeaders(tables.RoleServiceRole, "", map[string]string{"Prefer": "count=planned"})

	recorder := read(http.MethodGet, "/todos?done=is.false", "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Regexp(t, `^\*/[0-9]+$`, recorder.Header().Get("Content-Range"))
}

func TestAnonCanWriteWithoutReadingWhenAskingForNoRowsBack(t *testing.T) {
	client := newClient(t, messagesFixture)
	minimal := client.withHeaders(tables.RoleAnon, "", map[string]string{"Prefer": "return=minimal"})

	withRows := client.as(tables.RoleAnon, "")(http.MethodPost, "/messages", `{"body":"hello"}`)
	withoutRows := minimal(http.MethodPost, "/messages", `{"body":"hello"}`)

	assert.Equal(t, http.StatusForbidden, withRows.Code)
	assert.Equal(t, http.StatusCreated, withoutRows.Code, withoutRows.Body.String())
	assert.Empty(t, withoutRows.Body.String())
	assert.Len(t, rows(t, client.as(tables.RoleServiceRole, "")(http.MethodGet, "/messages", "")), 1)
}

func TestMinimalUpdatesAndDeletesStillApply(t *testing.T) {
	client := newClient(t)
	write := client.as(tables.RoleAuthenticated, alice)
	minimal := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{"Prefer": "return=minimal"})
	require.Equal(t, http.StatusCreated, write(http.MethodPost, "/todos", `[{"title":"keep"},{"title":"drop"}]`).Code)

	updated := minimal(http.MethodPatch, "/todos?title=eq.keep", `{"done":true}`)
	deleted := minimal(http.MethodDelete, "/todos?title=eq.drop", "")

	assert.Equal(t, http.StatusNoContent, updated.Code, updated.Body.String())
	assert.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	remaining := rows(t, write(http.MethodGet, "/todos", ""))
	require.Len(t, remaining, 1)
	assert.Equal(t, true, remaining[0]["done"])
}
