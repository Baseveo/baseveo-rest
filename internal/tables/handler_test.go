package tables_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/suggest"
	"github.com/baseveo/baseveo-rest/internal/openapi"
	"github.com/baseveo/baseveo-rest/internal/query"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

var todos = query.Table{
	Schema:     "public",
	Name:       "todos",
	Columns:    []query.Column{{Name: "id", Type: "bigint"}, {Name: "title", Type: "text"}},
	PrimaryKey: []string{"id"},
}

// fakeDatabase knows the todos table and records what it is asked to run.
type fakeDatabase struct {
	result     string
	rows       int64
	total      *int64
	runError   error
	ran        []query.Statement
	lastCaller tables.Caller
	// schemas are those Table and Functions were asked about.
	schemas []string
}

func (database *fakeDatabase) Table(_ context.Context, _, schema, name string) (query.Table, error) {
	database.schemas = append(database.schemas, schema)
	if name != "todos" {
		return query.Table{}, &tables.NotFoundError{Kind: tables.ErrTableNotFound, Suggestion: suggest.Closest(name, []string{"todos"})}
	}
	return todos, nil
}

var addTodo = query.Function{Schema: "public", Name: "add_todo", Arguments: []query.Argument{{Name: "title", Type: "text"}}}

// openTodos returns rows, which a call reads like a table.
var openTodos = query.Function{Schema: "public", Name: "open_todos", ReturnsSet: true, Columns: todos.Columns}

func (database *fakeDatabase) Functions(_ context.Context, _, schema, name string) ([]query.Function, error) {
	database.schemas = append(database.schemas, schema)
	switch name {
	case "add_todo":
		return []query.Function{addTodo}, nil
	case "open_todos":
		return []query.Function{openTodos}, nil
	}
	return nil, &tables.NotFoundError{Kind: tables.ErrFunctionNotFound, Suggestion: suggest.Closest(name, []string{"add_todo", "open_todos"})}
}

func (database *fakeDatabase) Describe(_ context.Context, role, schema string) (openapi.Catalog, error) {
	database.schemas = append(database.schemas, schema)
	database.lastCaller = tables.Caller{Role: role}
	return openapi.Catalog{
		Schema: schema,
		Tables: []openapi.Table{{Name: "todos", Columns: []openapi.Column{{Name: "id", Type: "bigint", HasDefault: true}}, PrimaryKey: []string{"id"}, Select: true}},
	}, nil
}

func (database *fakeDatabase) Run(_ context.Context, caller tables.Caller, statement query.Statement) (tables.Result, error) {
	database.ran = append(database.ran, statement)
	database.lastCaller = caller
	if database.runError != nil {
		return tables.Result{}, database.runError
	}
	return tables.Result{Body: []byte(database.result), Rows: database.rows, Total: database.total}, nil
}

func serve(t *testing.T, database *fakeDatabase, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	router := tables.NewHandler(database, []string{"public", "api"}, 100).Routes()
	request := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

var signedInAlice = map[string]string{tables.RoleHeader: "authenticated", tables.UserIDHeader: "alice-id"}

func TestEachMethodRunsItsStatementAndReturnsTheResult(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		body           string
		expectedStatus int
		expectedSQL    string
	}{
		{name: "read", method: http.MethodGet, target: "/todos", expectedStatus: http.StatusOK, expectedSQL: "SELECT coalesce"},
		{name: "insert", method: http.MethodPost, target: "/todos", body: `{"title":"milk"}`, expectedStatus: http.StatusCreated, expectedSQL: "WITH inserted_1"},
		{name: "update", method: http.MethodPatch, target: "/todos?id=eq.1", body: `{"title":"eggs"}`, expectedStatus: http.StatusOK, expectedSQL: "WITH updated"},
		{name: "delete", method: http.MethodDelete, target: "/todos?id=eq.1", expectedStatus: http.StatusOK, expectedSQL: "WITH deleted"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[{"id":1}]`}

			recorder := serve(t, database, test.method, test.target, test.body, signedInAlice)

			assert.Equal(t, test.expectedStatus, recorder.Code)
			assert.JSONEq(t, `[{"id":1}]`, recorder.Body.String())
			assert.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
			require.Len(t, database.ran, 1)
			assert.True(t, strings.HasPrefix(database.ran[0].SQL, test.expectedSQL), database.ran[0].SQL)
			assert.Equal(t, tables.Caller{Role: "authenticated", UserID: "alice-id"}, database.lastCaller)
		})
	}
}

func TestTheCallersMetadataReachesTheDatabase(t *testing.T) {
	database := &fakeDatabase{result: `[]`}

	serve(t, database, http.MethodGet, "/todos", "", map[string]string{
		tables.RoleHeader: "authenticated", tables.UserIDHeader: "alice-id",
		tables.UserMetadataHeader: `{"name":"Alice"}`, tables.AppMetadataHeader: `{"plan":"pro"}`,
	})

	assert.Equal(t, tables.Caller{
		Role: "authenticated", UserID: "alice-id", UserMetadata: `{"name":"Alice"}`, AppMetadata: `{"plan":"pro"}`,
	}, database.lastCaller)
}

func TestTheCallersClaimsReachTheDatabase(t *testing.T) {
	database := &fakeDatabase{result: `[]`}

	serve(t, database, http.MethodGet, "/todos", "", map[string]string{
		tables.RoleHeader: "authenticated", tables.UserIDHeader: "alice-id", tables.ClaimsHeader: `{"aal":"aal2"}`,
	})

	assert.Equal(t, tables.Caller{Role: "authenticated", UserID: "alice-id", Claims: `{"aal":"aal2"}`}, database.lastCaller)
}

func TestRejectsRequestsWithoutAValidIdentity(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
	}{
		{name: "no role", headers: map[string]string{}},
		{name: "unknown role", headers: map[string]string{tables.RoleHeader: "postgres"}},
		{name: "authenticated without user", headers: map[string]string{tables.RoleHeader: "authenticated"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, http.MethodGet, "/todos", "", test.headers)

			assert.Equal(t, http.StatusUnauthorized, recorder.Code)
			assert.Empty(t, database.ran)
		})
	}
}

func TestAcceptsAnonymousAndServiceCallers(t *testing.T) {
	tests := []struct {
		name string
		role string
	}{
		{name: "anon", role: "anon"},
		{name: "service role", role: "service_role"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, http.MethodGet, "/todos", "", map[string]string{tables.RoleHeader: test.role})

			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.Equal(t, tables.Caller{Role: test.role}, database.lastCaller)
		})
	}
}

func TestReportsUnknownTablesAndInvalidQueriesWithoutRunningAnything(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		expectedStatus int
		expectedError  string
	}{
		{name: "unknown table", method: http.MethodGet, target: "/secrets", expectedStatus: http.StatusNotFound, expectedError: "not_found"},
		{name: "unknown column", method: http.MethodGet, target: "/todos?owner=eq.1", expectedStatus: http.StatusBadRequest, expectedError: "invalid_query"},
		{name: "delete without filter", method: http.MethodDelete, target: "/todos", expectedStatus: http.StatusBadRequest, expectedError: "invalid_query"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, test.method, test.target, "", signedInAlice)

			assert.Equal(t, test.expectedStatus, recorder.Code)
			assert.Contains(t, recorder.Body.String(), test.expectedError)
			assert.Empty(t, database.ran)
		})
	}
}

func TestMapsDatabaseRefusalsToHTTPStatuses(t *testing.T) {
	tests := []struct {
		name            string
		runError        error
		expectedStatus  int
		expectedError   string
		expectedMessage string
	}{
		{
			name:            "permission denied",
			runError:        &tables.DatabaseError{Kind: tables.ErrPermissionDenied, Message: "permission denied for table todos"},
			expectedStatus:  http.StatusForbidden,
			expectedError:   "permission_denied",
			expectedMessage: "permission denied for table todos",
		},
		{
			name:            "conflict",
			runError:        &tables.DatabaseError{Kind: tables.ErrConflict, Message: "duplicate key value"},
			expectedStatus:  http.StatusConflict,
			expectedError:   "conflict",
			expectedMessage: "duplicate key value",
		},
		{
			name:            "invalid input",
			runError:        &tables.DatabaseError{Kind: tables.ErrInvalidInput, Message: "invalid input syntax for type bigint"},
			expectedStatus:  http.StatusBadRequest,
			expectedError:   "invalid_input",
			expectedMessage: "invalid input syntax for type bigint",
		},
		{
			name:            "timeout",
			runError:        &tables.DatabaseError{Kind: tables.ErrTimeout, Message: "canceling statement due to statement timeout"},
			expectedStatus:  http.StatusServiceUnavailable,
			expectedError:   "statement_timeout",
			expectedMessage: "the query took too long",
		},
		{
			name:            "anything else stays internal",
			runError:        errors.New("connection reset with internal details"),
			expectedStatus:  http.StatusInternalServerError,
			expectedError:   "internal_error",
			expectedMessage: "internal error",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{runError: test.runError}

			recorder := serve(t, database, http.MethodGet, "/todos", "", signedInAlice)

			assert.Equal(t, test.expectedStatus, recorder.Code)
			assert.JSONEq(t, `{"error":"`+test.expectedError+`","message":"`+test.expectedMessage+`"}`, recorder.Body.String())
		})
	}
}

func TestRejectsBodiesOverOneMebibyte(t *testing.T) {
	database := &fakeDatabase{}
	body := `{"title":"` + strings.Repeat("a", 1<<20) + `"}`

	recorder := serve(t, database, http.MethodPost, "/todos", body, signedInAlice)

	assert.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
	assert.Empty(t, database.ran)
}

func TestCallsAFunctionWithItsNamedArguments(t *testing.T) {
	database := &fakeDatabase{result: `{"id":1}`}

	recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"milk"}`, map[string]string{tables.RoleHeader: "anon"})

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.JSONEq(t, `{"id":1}`, recorder.Body.String())
	require.Len(t, database.ran, 1)
	assert.Equal(t, []any{`{"title":"milk"}`}, database.ran[0].Arguments)
	assert.Equal(t, tables.Caller{Role: "anon"}, database.lastCaller)
}

func TestGetCallsTakeTheirArgumentsFromTheQueryStringAndCannotWrite(t *testing.T) {
	database := &fakeDatabase{result: `{"id":1}`}

	recorder := serve(t, database, http.MethodGet, "/rpc/add_todo?title=milk", "", map[string]string{tables.RoleHeader: "anon"})

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Len(t, database.ran, 1)
	assert.True(t, database.ran[0].ReadOnly)
	assert.Equal(t, []any{`{"title":"milk"}`}, database.ran[0].Arguments)
}

func TestPostCallsMayWrite(t *testing.T) {
	database := &fakeDatabase{result: `{"id":1}`}

	serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"milk"}`, map[string]string{tables.RoleHeader: "anon"})

	require.Len(t, database.ran, 1)
	assert.False(t, database.ran[0].ReadOnly)
}

func TestRowsOfAFunctionAreCountedAndRangedLikeATable(t *testing.T) {
	total := int64(42)
	database := &fakeDatabase{result: `[]`, rows: 10, total: &total}
	headers := map[string]string{tables.RoleHeader: "anon", "Prefer": "count=exact"}

	recorder := serve(t, database, http.MethodGet, "/rpc/open_todos?limit=10&title=like.m*", "", headers)

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "0-9/42", recorder.Header().Get("Content-Range"))
}

func TestASingleValueFromAFunctionHasNoRange(t *testing.T) {
	database := &fakeDatabase{result: `{"id":1}`}

	recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"milk"}`, map[string]string{tables.RoleHeader: "anon"})

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Empty(t, recorder.Header().Get("Content-Range"))
}

func TestReportsUnknownFunctionsAndBadArgumentsWithoutRunningAnything(t *testing.T) {
	tests := []struct {
		name         string
		target       string
		body         string
		expectedCode int
		expectedErr  string
	}{
		{name: "unknown function", target: "/rpc/drop_everything", body: `{}`, expectedCode: http.StatusNotFound, expectedErr: "not_found"},
		{name: "unknown argument", target: "/rpc/add_todo", body: `{"title":"x","owner":"me"}`, expectedCode: http.StatusBadRequest, expectedErr: "invalid_query"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, http.MethodPost, test.target, test.body, map[string]string{tables.RoleHeader: "anon"})

			assert.Equal(t, test.expectedCode, recorder.Code)
			assert.Contains(t, recorder.Body.String(), test.expectedErr)
			assert.Empty(t, database.ran)
		})
	}
}

func TestRefusesFunctionCallsWithoutAnIdentity(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"milk"}`, nil)

	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.Empty(t, database.ran)
}

func TestTheSchemaComesFromTheProfileHeaderOfTheMethod(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		headers        map[string]string
		expectedSchema string
	}{
		{name: "default", method: http.MethodGet, target: "/todos", headers: map[string]string{}, expectedSchema: "public"},
		{name: "read", method: http.MethodGet, target: "/todos", headers: map[string]string{"Accept-Profile": "api"}, expectedSchema: "api"},
		{name: "write", method: http.MethodPost, target: "/todos", headers: map[string]string{"Content-Profile": "api"}, expectedSchema: "api"},
		{name: "call", method: http.MethodPost, target: "/rpc/add_todo", headers: map[string]string{"Content-Profile": "api"}, expectedSchema: "api"},
		{name: "write ignores Accept-Profile", method: http.MethodPost, target: "/todos", headers: map[string]string{"Accept-Profile": "api"}, expectedSchema: "public"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}
			test.headers[tables.RoleHeader] = "anon"

			recorder := serve(t, database, test.method, test.target, `{"title":"milk"}`, test.headers)

			assert.Equal(t, []string{test.expectedSchema}, database.schemas)
			assert.Equal(t, test.expectedSchema, recorder.Header().Get("Content-Profile"))
		})
	}
}

func TestASchemaThatIsNotExposedIsRefused(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodGet, "/todos", "", map[string]string{tables.RoleHeader: "anon", "Accept-Profile": "apj"})

	assert.Equal(t, http.StatusNotAcceptable, recorder.Code)
	assert.JSONEq(t, `{"error":"not_acceptable","reason":"unknown_schema","parameter":"Accept-Profile",
		"message":"schema \"apj\" is not exposed","expected":["public","api"],"suggestion":"api"}`, recorder.Body.String())
	assert.Empty(t, database.schemas)
}

func TestTheRootDescribesTheSchemaForTheCallersRole(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodGet, "/", "", map[string]string{tables.RoleHeader: "anon", "Accept-Profile": "api"})

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "application/openapi+json", recorder.Header().Get("Content-Type"))
	assert.Equal(t, []string{"api"}, database.schemas)
	assert.Equal(t, "anon", database.lastCaller.Role)
	assert.Contains(t, recorder.Body.String(), `"/todos":{"get"`)
}

func TestTheRootNeedsAnIdentity(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodGet, "/", "", nil)

	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.Empty(t, database.schemas)
}
