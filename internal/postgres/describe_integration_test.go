//go:build integration

package postgres_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const describeFixture = `
CREATE FUNCTION integration.public_double(value int) RETURNS int LANGUAGE sql AS $$ SELECT value * 2 $$;
CREATE FUNCTION integration.hidden() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;
REVOKE EXECUTE ON FUNCTION integration.hidden FROM PUBLIC;
COMMENT ON TABLE integration.tags IS 'Labels for todos.';
`

// paths reads the paths of the OpenAPI document, each with its methods.
func paths(t *testing.T, body []byte) map[string][]string {
	t.Helper()
	var document struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(body, &document))
	described := map[string][]string{}
	for path, methods := range document.Paths {
		for method := range methods {
			described[path] = append(described[path], method)
		}
	}
	return described
}

func TestTheDocumentShowsOnlyWhatTheRoleMayUse(t *testing.T) {
	client := newClient(t, describeFixture)

	asAnon := client.as("anon", "")(http.MethodGet, "/", "")
	asAlice := client.as("authenticated", alice)(http.MethodGet, "/", "")

	require.Equal(t, http.StatusOK, asAnon.Code, asAnon.Body.String())
	assert.Equal(t, "application/openapi+json", asAnon.Header().Get("Content-Type"))
	anonPaths := paths(t, asAnon.Body.Bytes())
	assert.ElementsMatch(t, []string{"get"}, anonPaths["/tags"])
	assert.NotContains(t, anonPaths, "/todos")
	assert.Contains(t, anonPaths, "/rpc/public_double")
	assert.NotContains(t, anonPaths, "/rpc/hidden")
	assert.Contains(t, asAnon.Body.String(), "Labels for todos.")

	alicePaths := paths(t, asAlice.Body.Bytes())
	assert.ElementsMatch(t, []string{"get", "post", "patch", "delete"}, alicePaths["/todos"])
	assert.NotContains(t, alicePaths, "/tags")
}

func TestTheDocumentFollowsTheProfileHeader(t *testing.T) {
	client := newClient(t)

	recorder := client.withHeaders("anon", "", map[string]string{"Accept-Profile": "integration_other"})(http.MethodGet, "/", "")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	described := paths(t, recorder.Body.Bytes())
	assert.ElementsMatch(t, []string{"get", "post"}, described["/todos"])
	assert.Contains(t, described, "/rpc/where_am_i")
}
