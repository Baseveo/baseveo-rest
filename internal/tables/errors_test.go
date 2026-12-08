package tables_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

var asService = map[string]string{tables.RoleHeader: "service_role"}

func TestInvalidQueriesSayWhereAndWhatWouldFit(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodGet, "/todos?id=not.eqq.1", "", signedInAlice)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{
		"error": "invalid_query",
		"reason": "unknown_operator",
		"message": "invalid query: unknown operator \"eqq\"",
		"parameter": "id",
		"position": 5,
		"expected": ["eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts"],
		"suggestion": "eq"
	}`, recorder.Body.String())
}

func TestUnknownTablesAndFunctionsComeWithTheClosestName(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		target   string
		body     string
		expected string
	}{
		{
			name:     "table",
			method:   http.MethodGet,
			target:   "/todo",
			expected: `{"error":"not_found","reason":"unknown_table","message":"no table or view with this name","suggestion":"todos"}`,
		},
		{
			name:     "function",
			method:   http.MethodPost,
			target:   "/rpc/add_todos",
			body:     `{}`,
			expected: `{"error":"not_found","reason":"unknown_function","message":"no callable function with this name","suggestion":"add_todo"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, test.method, test.target, test.body, signedInAlice)

			assert.Equal(t, http.StatusNotFound, recorder.Code)
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}
}

var duplicateEmail = &tables.DatabaseError{
	Kind:       tables.ErrConflict,
	Message:    `duplicate key value violates unique constraint "users_email_key"`,
	Code:       "23505",
	Reason:     "unique_violation",
	Detail:     "Key (email)=(bob@example.com) already exists.",
	Table:      "users",
	Constraint: "users_email_key",
	Columns:    []string{"email"},
}

func TestDatabaseErrorsNameWhatFailedButHideRowValuesFromClients(t *testing.T) {
	database := &fakeDatabase{runError: duplicateEmail}

	recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"x"}`, signedInAlice)

	assert.Equal(t, http.StatusConflict, recorder.Code)
	assert.JSONEq(t, `{
		"error": "conflict",
		"reason": "unique_violation",
		"message": "duplicate key value violates unique constraint \"users_email_key\"",
		"code": "23505",
		"table": "users",
		"constraint": "users_email_key",
		"columns": ["email"]
	}`, recorder.Body.String())
}

func TestDatabaseErrorDetailsReachTheServiceRole(t *testing.T) {
	database := &fakeDatabase{runError: duplicateEmail}

	recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"x"}`, asService)

	assert.Equal(t, http.StatusConflict, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"detail":"Key (email)=(bob@example.com) already exists."`)
}

func TestErrorsRaisedByAFunctionReachEveryCallerInFull(t *testing.T) {
	database := &fakeDatabase{runError: &tables.DatabaseError{
		Kind:    tables.ErrInvalidInput,
		Message: "the list is full",
		Code:    "P0001",
		Reason:  "raise_exception",
		Detail:  "A list holds at most 100 todos.",
		Hint:    "Archive done todos first.",
	}}

	recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"x"}`, signedInAlice)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{
		"error": "invalid_input",
		"reason": "raise_exception",
		"message": "the list is full",
		"code": "P0001",
		"detail": "A list holds at most 100 todos.",
		"hint": "Archive done todos first."
	}`, recorder.Body.String())
}

func TestAFunctionChoosesTheStatusOfItsError(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		expectedError string
	}{
		{name: "payment required", status: http.StatusPaymentRequired, expectedError: "payment_required"},
		{name: "not found", status: http.StatusNotFound, expectedError: "not_found"},
		{name: "unprocessable", status: http.StatusUnprocessableEntity, expectedError: "unprocessable_entity"},
		{name: "unavailable", status: http.StatusServiceUnavailable, expectedError: "service_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{runError: &tables.DatabaseError{
				Kind: tables.ErrRaised, Status: test.status, Message: "no credit left", Code: "PT402", Reason: "raise_exception",
				Detail: "The balance is 0.", Hint: "Top up the account.",
			}}

			recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"x"}`, signedInAlice)

			assert.Equal(t, test.status, recorder.Code)
			assert.JSONEq(t, `{
				"error": "`+test.expectedError+`",
				"reason": "raise_exception",
				"message": "no credit left",
				"code": "PT402",
				"detail": "The balance is 0.",
				"hint": "Top up the account."
			}`, recorder.Body.String())
		})
	}
}

func TestUnknownRoutesAndMethodsAnswerInJSON(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		expectedStatus int
		expectedBody   string
		expectedAllow  string
	}{
		{
			name:           "unknown route",
			method:         http.MethodGet,
			target:         "/rpc/add_todo/extra",
			expectedStatus: http.StatusNotFound,
			expectedBody:   `{"error":"not_found","reason":"unknown_route","message":"no route GET /rpc/add_todo/extra"}`,
		},
		{
			name:           "method not accepted",
			method:         http.MethodTrace,
			target:         "/todos",
			expectedStatus: http.StatusMethodNotAllowed,
			expectedBody:   `{"error":"method_not_allowed","message":"TRACE is not accepted on /todos","expected":["DELETE","GET","HEAD","PATCH","POST","PUT"]}`,
			expectedAllow:  "DELETE, GET, HEAD, PATCH, POST, PUT",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, test.method, test.target, "", signedInAlice)

			assert.Equal(t, test.expectedStatus, recorder.Code)
			assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
			assert.JSONEq(t, test.expectedBody, recorder.Body.String())
			assert.Equal(t, test.expectedAllow, recorder.Header().Get("Allow"))
		})
	}
}
