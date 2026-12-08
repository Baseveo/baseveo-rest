package tables_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

const objectType = "application/vnd.baseveo.object+json"

func TestASingleRowComesBackAsAnObject(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		body   string
		status int
	}{
		{name: "read", method: http.MethodGet, target: "/todos?id=eq.1", status: http.StatusOK},
		{name: "insert", method: http.MethodPost, target: "/todos", body: `{"title":"milk"}`, status: http.StatusCreated},
		{name: "update", method: http.MethodPatch, target: "/todos?id=eq.1", body: `{"title":"eggs"}`, status: http.StatusOK},
		{name: "delete", method: http.MethodDelete, target: "/todos?id=eq.1", status: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[{"id":1}]`, rows: 1}

			recorder := serve(t, database, test.method, test.target, test.body, withHeader("Accept", objectType))

			assert.Equal(t, test.status, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, `{"id":1}`, recorder.Body.String())
			assert.Equal(t, objectType, recorder.Header().Get("Content-Type"))
			require.Len(t, database.ran, 1)
			assert.True(t, database.ran[0].Single)
		})
	}
}

func TestAnObjectNeedsExactlyOneRow(t *testing.T) {
	tests := []struct {
		name         string
		refusal      error
		expectedCode int
		expectedBody string
	}{
		{
			name: "none", refusal: tables.ErrNoRows, expectedCode: http.StatusNotFound,
			expectedBody: `{"error":"not_found","reason":"no_rows","message":"no row matches the request"}`,
		},
		{
			name: "several", refusal: tables.ErrMultipleRows, expectedCode: http.StatusNotAcceptable,
			expectedBody: `{"error":"not_acceptable","reason":"multiple_rows",
				"message":"several rows match the request, and a single object was asked for: nothing was changed"}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{runError: test.refusal}

			recorder := serve(t, database, http.MethodPatch, "/todos?title=eq.milk", `{"title":"eggs"}`, withHeader("Accept", objectType))

			assert.Equal(t, test.expectedCode, recorder.Code)
			assert.JSONEq(t, test.expectedBody, recorder.Body.String())
		})
	}
}

func TestAnObjectIsChosenOnlyWhenTheClientAcceptsIt(t *testing.T) {
	database := &fakeDatabase{result: `[{"id":1}]`, rows: 1}

	recorder := serve(t, database, http.MethodGet, "/todos", "", withHeader("Accept", objectType+";q=0, application/json"))

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `[{"id":1}]`, recorder.Body.String())
	require.Len(t, database.ran, 1)
	assert.False(t, database.ran[0].Single)
}

func TestAnObjectWithNoRowsBackIsRefused(t *testing.T) {
	database := &fakeDatabase{}
	headers := withHeader("Accept", objectType)
	headers["Prefer"] = "return=minimal"

	recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"milk"}`, headers)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{"error":"invalid_query","reason":"object_with_minimal_return","parameter":"Accept",
		"message":"return=minimal sends nothing back, so there is no object to send: drop one of the two"}`, recorder.Body.String())
	assert.Empty(t, database.ran)
}

func TestFunctionsReturningOneValueDoNotAnswerWithAnObject(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodPost, "/rpc/add_todo", `{"title":"milk"}`, withHeader("Accept", objectType))

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{"error":"invalid_query","reason":"not_rows_result",
		"message":"invalid query: add_todo does not return rows: counting and single objects apply to functions that return a set of rows"}`, recorder.Body.String())
	assert.Empty(t, database.ran)
}

func TestFunctionsReturningRowsAnswerWithAnObject(t *testing.T) {
	database := &fakeDatabase{result: `[{"id":1}]`, rows: 1}

	recorder := serve(t, database, http.MethodGet, "/rpc/open_todos?id=eq.1", "", withHeader("Accept", objectType))

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `{"id":1}`, recorder.Body.String())
	require.Len(t, database.ran, 1)
	assert.True(t, database.ran[0].Single)
}
