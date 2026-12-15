package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/config"
)

const gatewaySecret = "a-gateway-secret-of-at-least-32-bytes"

func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := values[name]
		return value, found
	}
}

func TestLoadAppliesDefaults(t *testing.T) {
	settings, err := config.Load(environment(map[string]string{
		"DATABASE_URL": "postgres://authenticator@localhost/baseveo", "OWNER_DATABASE_URL": "postgres://owner@localhost/baseveo", "GATEWAY_SECRET": gatewaySecret,
	}))

	require.NoError(t, err)
	assert.Equal(t, config.Config{
		Port:             "8002",
		DatabaseURL:      "postgres://authenticator@localhost/baseveo",
		OwnerDatabaseURL: "postgres://owner@localhost/baseveo",
		GatewaySecret:    gatewaySecret,
		Schemas:          []string{"public"},
		MaxRows:          1000,
		StatementTimeout: 10 * time.Second,
	}, settings)
}

func TestLoadReportsEveryProblem(t *testing.T) {
	tests := []struct {
		name            string
		values          map[string]string
		expectedProblem string
	}{
		{name: "missing database URL", values: map[string]string{}, expectedProblem: "DATABASE_URL is required"},
		{name: "missing owner database URL", values: map[string]string{"DATABASE_URL": "postgres://x"}, expectedProblem: "OWNER_DATABASE_URL is required"},
		{name: "missing gateway secret", values: map[string]string{"DATABASE_URL": "postgres://x"}, expectedProblem: "GATEWAY_SECRET must be at least 32 bytes"},
		{name: "short gateway secret", values: map[string]string{"DATABASE_URL": "postgres://x", "GATEWAY_SECRET": "short"}, expectedProblem: "GATEWAY_SECRET must be at least 32 bytes"},
		{name: "internal schema exposed", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMA": "auth"}, expectedProblem: `internal schema "auth"`},
		{name: "storage schema exposed", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMA": "storage"}, expectedProblem: `internal schema "storage"`},
		{name: "internal schema in a list", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMAS": "public,auth"}, expectedProblem: `internal schema "auth"`},
		{name: "both settings", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMAS": "public", "DB_SCHEMA": "api"}, expectedProblem: "not both"},
		{name: "empty name in a list", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMAS": "public,,api"}, expectedProblem: "empty name"},
		{name: "schema named twice", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMAS": "public, public"}, expectedProblem: `names "public" twice`},
		{name: "zero max rows", values: map[string]string{"DATABASE_URL": "postgres://x", "MAX_ROWS": "0"}, expectedProblem: "MAX_ROWS must be a positive integer"},
		{name: "unparsable timeout", values: map[string]string{"DATABASE_URL": "postgres://x", "STATEMENT_TIMEOUT": "soon"}, expectedProblem: "STATEMENT_TIMEOUT"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.Load(environment(test.values))

			require.ErrorContains(t, err, test.expectedProblem)
		})
	}
}

func TestLoadReadsTheExposedSchemas(t *testing.T) {
	tests := []struct {
		name     string
		values   map[string]string
		expected []string
	}{
		{name: "a list, first one by default", values: map[string]string{"DB_SCHEMAS": "api, public"}, expected: []string{"api", "public"}},
		{name: "a single schema", values: map[string]string{"DB_SCHEMA": "api"}, expected: []string{"api"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.values["DATABASE_URL"], test.values["OWNER_DATABASE_URL"], test.values["GATEWAY_SECRET"] = "postgres://x", "postgres://y", gatewaySecret

			settings, err := config.Load(environment(test.values))

			require.NoError(t, err)
			assert.Equal(t, test.expected, settings.Schemas)
		})
	}
}
