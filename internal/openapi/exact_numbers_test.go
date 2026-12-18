package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/openapi"
	"github.com/baseveo/baseveo-rest/internal/query"
)

func TestExactNumbersAreDescribedAsStrings(t *testing.T) {
	payments := openapi.Table{
		Name: "payments",
		Columns: []openapi.Column{
			{Name: "id", Type: "bigint", ExactType: "bigint", HasDefault: true},
			{Name: "amount", Type: "numeric(14,2)", ExactType: "numeric"},
			{Name: "splits", Type: "numeric[]", ExactType: "numeric[]"},
			{Name: "price", Type: "money_amount", ExactType: "numeric"},
			{Name: "ratio", Type: "double precision"},
			{Name: "quantity", Type: "integer"},
		},
		Select: true,
	}

	decoded := document(t, openapi.Catalog{Schema: "public", Tables: []openapi.Table{payments}})

	row, err := json.Marshal(decoded["components"].(map[string]any)["schemas"].(map[string]any)["payments"].(map[string]any)["properties"])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"id": {"type": "string", "pattern": "^-?[0-9]+$", "description": "SQL type: bigint."},
		"amount": {"type": "string", "format": "decimal", "description": "SQL type: numeric(14,2)."},
		"splits": {"type": "array", "items": {"type": "string", "format": "decimal"}, "description": "SQL type: numeric[]."},
		"price": {"type": "string", "format": "decimal", "description": "SQL type: money_amount."},
		"ratio": {"type": "number", "description": "SQL type: double precision."},
		"quantity": {"type": "integer", "description": "SQL type: integer."}
	}`, string(row))
}

func TestFunctionsReturningExactNumbersAreDescribedAsStrings(t *testing.T) {
	tests := []struct {
		name     string
		function query.Function
		expected string
	}{
		{name: "a numeric value", function: query.Function{Name: "balance", ExactType: "numeric"}, expected: `{"type": "string", "format": "decimal"}`},
		{
			name:     "a set of bigint values",
			function: query.Function{Name: "payment_ids", ReturnsSet: true, ExactType: "bigint"},
			expected: `{"type": "array", "items": {"type": "string", "pattern": "^-?[0-9]+$"}}`,
		},
		{
			name:     "rows with a domain over numeric",
			function: query.Function{Name: "fees", ReturnsSet: true, Columns: []query.Column{{Name: "fee", Type: "money_amount", ExactType: "numeric"}}},
			expected: `{"type": "array", "items": {"type": "object", "properties": {"fee": {"type": "string", "format": "decimal"}}}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			decoded := document(t, openapi.Catalog{Schema: "public", Functions: []query.Function{test.function}})

			post := decoded["paths"].(map[string]any)["/rpc/"+test.function.Name].(map[string]any)["post"].(map[string]any)
			schema, err := json.Marshal(post["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"])
			require.NoError(t, err)
			assert.JSONEq(t, test.expected, string(schema))
		})
	}
}
