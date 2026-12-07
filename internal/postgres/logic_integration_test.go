//go:build integration

package postgres_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

func TestOrFiltersStayWithinTheRowsTheCallerCanSee(t *testing.T) {
	client := newClient(t)
	require.Equal(t, http.StatusCreated, client.as(tables.RoleAuthenticated, alice)(http.MethodPost, "/todos", `[{"title":"a"},{"title":"b"},{"title":"c, d"}]`).Code)
	require.Equal(t, http.StatusCreated, client.as(tables.RoleAuthenticated, bob)(http.MethodPost, "/todos", `{"title":"a"}`).Code)

	recorder := client.as(tables.RoleAuthenticated, alice)(http.MethodGet, `/todos?order=id&or=(title.eq.a,title.eq."c,%20d")`, "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, []string{"a", "c, d"}, titles(t, recorder))
}
