//go:build integration

package postgres_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

func TestOneRowComesBackAsAnObject(t *testing.T) {
	client := newClient(t)
	require.Equal(t, http.StatusCreated, client.as(tables.RoleAuthenticated, alice)(http.MethodPost, "/todos", `[{"title":"a"},{"title":"b"}]`).Code)
	single := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{"Accept": tables.ObjectMediaType})

	found := single(http.MethodGet, "/todos?title=eq.a&select=title", "")
	missing := single(http.MethodGet, "/todos?title=eq.z", "")

	assert.Equal(t, http.StatusOK, found.Code, found.Body.String())
	assert.JSONEq(t, `{"title":"a"}`, found.Body.String())
	assert.Equal(t, http.StatusNotFound, missing.Code)
	assert.Equal(t, "no_rows", decodeError(t, missing)["reason"])
}

func TestAWriteThatTouchesSeveralRowsWhenOneWasAskedForChangesNothing(t *testing.T) {
	client := newClient(t)
	write := client.as(tables.RoleAuthenticated, alice)
	require.Equal(t, http.StatusCreated, write(http.MethodPost, "/todos", `[{"title":"a"},{"title":"b"}]`).Code)
	single := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{"Accept": tables.ObjectMediaType})

	recorder := single(http.MethodPatch, "/todos?done=is.false", `{"done":true}`)

	assert.Equal(t, http.StatusNotAcceptable, recorder.Code, recorder.Body.String())
	assert.Equal(t, "multiple_rows", decodeError(t, recorder)["reason"])
	var stillOpen []map[string]any
	require.NoError(t, json.Unmarshal(write(http.MethodGet, "/todos?done=is.false", "").Body.Bytes(), &stillOpen))
	assert.Len(t, stillOpen, 2)
}
