//go:build integration

package postgres_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestsReachTheSchemaTheyName(t *testing.T) {
	client := newClient(t)
	tests := []struct {
		name            string
		method          string
		target          string
		body            string
		headers         map[string]string
		expectedStatus  int
		expected        string
		expectedProfile string
	}{
		{
			name: "read in the default schema", method: http.MethodGet, target: "/tags?select=name",
			expectedStatus: http.StatusOK, expected: `[]`, expectedProfile: "integration",
		},
		{
			name: "read in another schema", method: http.MethodGet, target: "/todos?select=label",
			headers:        map[string]string{"Accept-Profile": "integration_other"},
			expectedStatus: http.StatusOK, expected: `[{"label":"from the other schema"}]`, expectedProfile: "integration_other",
		},
		{
			name: "write in another schema", method: http.MethodPost, target: "/todos?select=id", body: `{"id":2,"label":"new"}`,
			headers:        map[string]string{"Content-Profile": "integration_other", "Prefer": "return=representation"},
			expectedStatus: http.StatusCreated, expected: `[{"id":2}]`, expectedProfile: "integration_other",
		},
		{
			name: "call in another schema", method: http.MethodPost, target: "/rpc/where_am_i",
			headers:        map[string]string{"Content-Profile": "integration_other"},
			expectedStatus: http.StatusOK, expected: `"other"`, expectedProfile: "integration_other",
		},
		{
			name: "function of another schema without its header", method: http.MethodPost, target: "/rpc/where_am_i",
			expectedStatus: http.StatusNotFound, expectedProfile: "integration",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := client.withHeaders("anon", "", test.headers)(test.method, test.target, test.body)

			require.Equal(t, test.expectedStatus, recorder.Code, recorder.Body.String())
			if test.expected != "" {
				assert.JSONEq(t, test.expected, recorder.Body.String())
			}
			assert.Equal(t, test.expectedProfile, recorder.Header().Get("Content-Profile"))
		})
	}
}
