// Package config reads the rest service settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baseveo/baseveo-go/gatewayauth"
)

// internalSchemas hold Baseveo's own data and must never be exposed through the API.
var internalSchemas = []string{"auth", "rest", "storage", "baseveo", "pg_catalog", "information_schema"}

// Config holds the rest service settings.
type Config struct {
	Port string
	// DatabaseURL connects as the login role requests run from, which can reach nothing but
	// the three request roles.
	DatabaseURL string
	// OwnerDatabaseURL connects as the owner of the exposed schemas, only at start-up, to run
	// the migrations.
	OwnerDatabaseURL string
	// GatewaySecret is what the gateway sends to show that a request comes from it.
	GatewaySecret string
	// Schemas are those the API exposes; the first is served when a request names none.
	Schemas          []string
	MaxRows          int
	StatementTimeout time.Duration
}

// Port returns the port the service listens on. It needs no other setting, for the healthcheck
// command.
func Port(lookup func(string) (string, bool)) string {
	return valueOr(lookup, "PORT", "8002")
}

// Load reads the settings through lookup (os.LookupEnv in production) and reports every problem at once.
func Load(lookup func(string) (string, bool)) (Config, error) {
	var problems []error

	settings := Config{
		Port:             Port(lookup),
		DatabaseURL:      valueOr(lookup, "DATABASE_URL", ""),
		OwnerDatabaseURL: valueOr(lookup, "OWNER_DATABASE_URL", ""),
		GatewaySecret:    valueOr(lookup, "GATEWAY_SECRET", ""),
	}
	if settings.DatabaseURL == "" {
		problems = append(problems, errors.New("DATABASE_URL is required"))
	}
	if settings.OwnerDatabaseURL == "" {
		problems = append(problems, errors.New("OWNER_DATABASE_URL is required: the owner runs the migrations, and DATABASE_URL is now the login role requests run from"))
	}
	if len(settings.GatewaySecret) < gatewayauth.MinimumSecretBytes {
		problems = append(problems, fmt.Errorf("GATEWAY_SECRET must be at least %d bytes", gatewayauth.MinimumSecretBytes))
	}
	schemas, err := exposedSchemas(lookup)
	if err != nil {
		problems = append(problems, err)
	}
	settings.Schemas = schemas

	maxRows, err := strconv.Atoi(valueOr(lookup, "MAX_ROWS", "1000"))
	if err != nil || maxRows <= 0 {
		problems = append(problems, errors.New("MAX_ROWS must be a positive integer"))
	}
	settings.MaxRows = maxRows

	statementTimeout, err := time.ParseDuration(valueOr(lookup, "STATEMENT_TIMEOUT", "10s"))
	if err != nil || statementTimeout < time.Millisecond {
		problems = append(problems, errors.New("STATEMENT_TIMEOUT must be a duration of at least 1ms, such as 10s"))
	}
	settings.StatementTimeout = statementTimeout

	if len(problems) > 0 {
		return Config{}, errors.Join(problems...)
	}
	return settings, nil
}

// exposedSchemas reads DB_SCHEMAS, a comma-separated list, or DB_SCHEMA, a single schema kept
// for existing configurations. Giving both would leave one of them silently ignored.
func exposedSchemas(lookup func(string) (string, bool)) ([]string, error) {
	list := valueOr(lookup, "DB_SCHEMAS", "")
	single := valueOr(lookup, "DB_SCHEMA", "")
	if list != "" && single != "" {
		return nil, errors.New("set DB_SCHEMAS or DB_SCHEMA, not both")
	}
	if list == "" {
		list = valueOr(lookup, "DB_SCHEMA", "public")
	}
	var schemas []string
	for schema := range strings.SplitSeq(list, ",") {
		schema = strings.TrimSpace(schema)
		switch {
		case schema == "":
			return nil, errors.New("DB_SCHEMAS must not hold an empty name")
		case slices.Contains(internalSchemas, schema):
			return nil, fmt.Errorf("DB_SCHEMAS must not hold the internal schema %q", schema)
		case slices.Contains(schemas, schema):
			return nil, fmt.Errorf("DB_SCHEMAS names %q twice", schema)
		}
		schemas = append(schemas, schema)
	}
	return schemas, nil
}

func valueOr(lookup func(string) (string, bool), name, fallback string) string {
	if value, found := lookup(name); found && value != "" {
		return value
	}
	return fallback
}
