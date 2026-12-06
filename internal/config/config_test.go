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
	settings, err := config.Load(environment(map[string]string{"DATABASE_URL": "postgres://localhost/baseveo", "GATEWAY_SECRET": gatewaySecret}))

	require.NoError(t, err)
	assert.Equal(t, config.Config{
		Port:             "8002",
		DatabaseURL:      "postgres://localhost/baseveo",
		GatewaySecret:    gatewaySecret,
		Schema:           "public",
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
		{name: "missing gateway secret", values: map[string]string{"DATABASE_URL": "postgres://x"}, expectedProblem: "GATEWAY_SECRET must be at least 32 bytes"},
		{name: "short gateway secret", values: map[string]string{"DATABASE_URL": "postgres://x", "GATEWAY_SECRET": "short"}, expectedProblem: "GATEWAY_SECRET must be at least 32 bytes"},
		{name: "internal schema exposed", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMA": "auth"}, expectedProblem: `internal schema "auth"`},
		{name: "storage schema exposed", values: map[string]string{"DATABASE_URL": "postgres://x", "DB_SCHEMA": "storage"}, expectedProblem: `internal schema "storage"`},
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
