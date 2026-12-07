//go:build integration

package postgres_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

// premiumFixture keeps reports to callers whose app_metadata says they pay, as an
// application would with a plan set by its server (decision 0018).
const premiumFixture = `
CREATE TABLE integration.reports (id bigint PRIMARY KEY, title text NOT NULL);
INSERT INTO integration.reports VALUES (1, 'Quarterly numbers');
ALTER TABLE integration.reports ENABLE ROW LEVEL SECURITY;
GRANT SELECT ON integration.reports TO authenticated;
CREATE POLICY paying_readers ON integration.reports FOR SELECT
    USING (baseveo.app_metadata()->>'plan' = 'pro');
`

func TestPoliciesReadTheCallersAppMetadata(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
		expected []string
	}{
		{name: "paying user", metadata: `{"plan":"pro"}`, expected: []string{"Quarterly numbers"}},
		{name: "free user", metadata: `{"plan":"free"}`, expected: nil},
		{name: "token without metadata", metadata: "", expected: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := newClient(t, premiumFixture)
			read := client.withHeaders(tables.RoleAuthenticated, alice, map[string]string{tables.AppMetadataHeader: test.metadata})

			recorder := read(http.MethodGet, "/reports?select=title", "")

			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, test.expected, titles(t, recorder))
		})
	}
}
