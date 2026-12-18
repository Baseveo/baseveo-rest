package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/openapi"
	"github.com/baseveo/baseveo-rest/internal/query"
)

var todos = openapi.Table{
	Name:        "todos",
	Description: "Things to do.",
	Columns: []openapi.Column{
		{Name: "id", Type: "bigint", HasDefault: true},
		{Name: "title", Type: "text", Description: "What to do."},
		{Name: "done", Type: "boolean", Default: "false", HasDefault: true},
		{Name: "due", Type: "timestamp with time zone", Nullable: true},
		{Name: "tags", Type: "text[]", Nullable: true},
	},
	PrimaryKey: []string{"id"},
	Select:     true,
	Insert:     true,
}

// document builds the document of catalog and reads it back as plain JSON values.
func document(t *testing.T, catalog openapi.Catalog) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(openapi.Document(catalog))
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	return decoded
}

func TestARowSchemaDescribesColumnsTypesAndWhatAnInsertNeeds(t *testing.T) {
	decoded := document(t, openapi.Catalog{Schema: "public", Tables: []openapi.Table{todos}})

	row, err := json.Marshal(decoded["components"].(map[string]any)["schemas"].(map[string]any)["todos"])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"type": "object",
		"description": "Things to do.",
		"required": ["title"],
		"properties": {
			"id": {"type": "string", "pattern": "^-?[0-9]+$", "description": "Primary key. SQL type: bigint."},
			"title": {"type": "string", "description": "What to do. SQL type: text."},
			"done": {"type": "boolean", "description": "Default: false. SQL type: boolean."},
			"due": {"anyOf": [{"type": "string", "format": "date-time"}, {"type": "null"}], "description": "SQL type: timestamp with time zone."},
			"tags": {"anyOf": [{"type": "array", "items": {"type": "string"}}, {"type": "null"}], "description": "SQL type: text[]."}
		}
	}`, string(row))
}

func TestOnlyTheMethodsTheRoleMayUseAreDescribed(t *testing.T) {
	decoded := document(t, openapi.Catalog{Schema: "public", Tables: []openapi.Table{todos}})

	path := decoded["paths"].(map[string]any)["/todos"].(map[string]any)
	assert.Contains(t, path, "get")
	assert.Contains(t, path, "post")
	assert.NotContains(t, path, "patch")
	assert.NotContains(t, path, "delete")
}

func TestFunctionsAreDescribedWithTheirArgumentsAndResult(t *testing.T) {
	search := query.Function{
		Schema: "public", Name: "search", ReturnsSet: true,
		Arguments: []query.Argument{{Name: "term", Type: "text"}, {Name: "limit", Type: "integer", HasDefault: true}},
		Columns:   []query.Column{{Name: "id", Type: "bigint"}},
	}

	decoded := document(t, openapi.Catalog{Schema: "public", Functions: []query.Function{search}})

	post, err := json.Marshal(decoded["paths"].(map[string]any)["/rpc/search"].(map[string]any)["post"])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"summary": "Call search",
		"requestBody": {"content": {"application/json": {"schema": {
			"type": "object", "required": ["term"],
			"properties": {"term": {"type": "string"}, "limit": {"type": "integer"}}
		}}}},
		"responses": {"200": {"description": "The result of the function.", "content": {"application/json": {"schema": {
			"type": "array", "items": {"type": "object", "properties": {"id": {"type": "string", "pattern": "^-?[0-9]+$"}}}
		}}}}}
	}`, string(post))
}

func TestTheDocumentIsOpenAPI31(t *testing.T) {
	decoded := document(t, openapi.Catalog{Schema: "public"})

	assert.Equal(t, "3.1.0", decoded["openapi"])
	assert.Equal(t, map[string]any{}, decoded["paths"])
}
