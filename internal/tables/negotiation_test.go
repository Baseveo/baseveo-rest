package tables_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

func withHeader(name, value string) map[string]string {
	headers := map[string]string{name: value}
	for header, role := range signedInAlice {
		headers[header] = role
	}
	return headers
}

func TestResponsesInJSONAreAccepted(t *testing.T) {
	tests := []struct {
		name   string
		accept string
	}{
		{name: "JSON", accept: "application/json"},
		{name: "JSON with charset", accept: "application/json; charset=utf-8"},
		{name: "any application type", accept: "application/*"},
		{name: "anything", accept: "*/*"},
		{name: "a browser", accept: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
		{name: "JSON among others", accept: "text/csv, application/json;q=0.5"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, http.MethodGet, "/todos", "", withHeader("Accept", test.accept))

			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		})
	}
}

func TestResponsesOtherThanJSONAreRefused(t *testing.T) {
	tests := []struct {
		name   string
		accept string
	}{
		{name: "CSV", accept: "text/csv"},
		{name: "PostgREST's single object", accept: "application/vnd.pgrst.object+json"},
		{name: "JSON ruled out", accept: "application/json;q=0, */*"},
		{name: "everything ruled out", accept: "*/*;q=0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, http.MethodGet, "/todos", "", withHeader("Accept", test.accept))

			assert.Equal(t, http.StatusNotAcceptable, recorder.Code)
			assert.JSONEq(t, `{"error":"not_acceptable","reason":"unsupported_media_type","parameter":"Accept",
				"message":"responses are JSON: send Accept: application/json, or application/vnd.baseveo.object+json for a single row",
				"expected":["application/json","application/vnd.baseveo.object+json"]}`, recorder.Body.String())
			assert.Empty(t, database.ran)
		})
	}
}

func TestPreferencesRestAppliesAreAccepted(t *testing.T) {
	tests := []struct {
		name   string
		prefer string
	}{
		{name: "rows back", prefer: "return=representation"},
		{name: "spaces and case", prefer: " Return = representation "},
		{name: "empty", prefer: ""},
		{name: "repeated", prefer: "return=representation, return=representation"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[{"id":1}]`}

			recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"milk"}`, withHeader("Prefer", test.prefer))

			assert.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
		})
	}
}

func TestOtherPreferencesAreRefusedRatherThanIgnored(t *testing.T) {
	tests := []struct {
		name             string
		method           string
		target           string
		prefer           string
		expected         string
		expectedAccepted string
	}{
		{
			name: "count on a write", method: http.MethodPost, target: "/todos", prefer: "return=representation, count=exact", expected: "count=exact",
			expectedAccepted: `["resolution=ignore-duplicates","resolution=merge-duplicates","return=minimal","return=representation"]`,
		},
		{
			name: "unknown return", method: http.MethodPatch, target: "/todos?id=eq.1", prefer: "return=headers-only", expected: "return=headers-only",
			expectedAccepted: `["return=minimal","return=representation"]`,
		},
		{
			name: "return on a read", method: http.MethodGet, target: "/todos", prefer: "return=minimal", expected: "return=minimal",
			expectedAccepted: `["count=estimated","count=exact","count=planned"]`,
		},
		{
			name: "no rows back from a function", method: http.MethodPost, target: "/rpc/add_todo", prefer: "return=minimal", expected: "return=minimal",
			expectedAccepted: `["count=estimated","count=exact","count=planned","return=representation"]`,
		},
		{
			name: "strict handling", method: http.MethodGet, target: "/todos", prefer: "handling=strict", expected: "handling=strict",
			expectedAccepted: `["count=estimated","count=exact","count=planned"]`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, test.method, test.target, `{"title":"milk"}`, withHeader("Prefer", test.prefer))

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.JSONEq(t, `{"error":"invalid_query","reason":"unsupported_preference","parameter":"Prefer",
				"message":"preference \"`+test.expected+`\" is not supported on this request",
				"expected":`+test.expectedAccepted+`}`, recorder.Body.String())
			assert.Empty(t, database.ran)
		})
	}
}

func TestContradictoryPreferencesAreRefused(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"milk"}`, withHeader("Prefer", "return=minimal, return=representation"))

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{"error":"invalid_query","reason":"conflicting_preferences","parameter":"Prefer",
		"message":"preferences \"return=minimal\" and \"return=representation\" contradict each other"}`, recorder.Body.String())
	assert.Empty(t, database.ran)
}

func TestARangeHeaderIsRefusedRatherThanIgnored(t *testing.T) {
	database := &fakeDatabase{}

	recorder := serve(t, database, http.MethodGet, "/todos", "", withHeader("Range", "0-9"))

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{"error":"invalid_query","reason":"unsupported_header","parameter":"Range",
		"message":"the Range header is not supported: paginate with the limit and offset parameters"}`, recorder.Body.String())
	assert.Empty(t, database.ran)
}

func TestReadsSayWhichRowsTheyReturn(t *testing.T) {
	total := int64(134)
	none := int64(0)
	tests := []struct {
		name          string
		target        string
		prefer        string
		rows          int64
		total         *int64
		expectedRange string
	}{
		{name: "not counted", target: "/todos", rows: 20, expectedRange: "0-19/*"},
		{name: "from an offset", target: "/todos?offset=40&limit=20", rows: 20, expectedRange: "40-59/*"},
		{name: "counted", target: "/todos?limit=20", prefer: "count=exact", rows: 20, total: &total, expectedRange: "0-19/134"},
		{name: "nothing found", target: "/todos", prefer: "count=planned", total: &none, expectedRange: "*/0"},
		{name: "beyond the last row", target: "/todos?offset=500", expectedRange: "*/*"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`, rows: test.rows, total: test.total}

			recorder := serve(t, database, http.MethodGet, test.target, "", withHeader("Prefer", test.prefer))

			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, test.expectedRange, recorder.Header().Get("Content-Range"))
		})
	}
}

func TestTheCountAskedForReachesTheStatement(t *testing.T) {
	tests := []struct {
		prefer   string
		expected query.CountMode
	}{
		{prefer: "count=exact", expected: query.CountExact},
		{prefer: "count=planned", expected: query.CountPlanned},
		{prefer: "Count = Estimated", expected: query.CountEstimated},
	}
	for _, test := range tests {
		t.Run(test.prefer, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			serve(t, database, http.MethodGet, "/todos", "", withHeader("Prefer", test.prefer))

			require.Len(t, database.ran, 1)
			require.NotNil(t, database.ran[0].Count)
			assert.Equal(t, test.expected, database.ran[0].Count.Mode)
		})
	}
}

func TestMinimalWritesAnswerWithoutABody(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		body           string
		expectedStatus int
	}{
		{name: "insert", method: http.MethodPost, target: "/todos", body: `{"title":"milk"}`, expectedStatus: http.StatusCreated},
		{name: "update", method: http.MethodPatch, target: "/todos?id=eq.1", body: `{"title":"eggs"}`, expectedStatus: http.StatusNoContent},
		{name: "delete", method: http.MethodDelete, target: "/todos?id=eq.1", expectedStatus: http.StatusNoContent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{}

			recorder := serve(t, database, test.method, test.target, test.body, withHeader("Prefer", "return=minimal"))

			assert.Equal(t, test.expectedStatus, recorder.Code)
			assert.Empty(t, recorder.Body.String())
			assert.Empty(t, recorder.Header().Get("Content-Range"))
			require.Len(t, database.ran, 1)
			assert.True(t, database.ran[0].Minimal)
		})
	}
}

func TestUpsertsAreAcceptedOnInsertsOnly(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		target         string
		expectedStatus int
	}{
		{name: "insert", method: http.MethodPost, target: "/todos", expectedStatus: http.StatusCreated},
		{name: "update", method: http.MethodPatch, target: "/todos?id=eq.1", expectedStatus: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, test.method, test.target, `{"title":"milk"}`, withHeader("Prefer", "resolution=merge-duplicates"))

			assert.Equal(t, test.expectedStatus, recorder.Code, recorder.Body.String())
		})
	}
}

func TestPutRunsTheReplacementOfTheRow(t *testing.T) {
	database := &fakeDatabase{result: `[{"id":1,"title":"milk"}]`, rows: 1}

	recorder := serve(t, database, http.MethodPut, "/todos?id=eq.1", `{"id":1,"title":"milk"}`, signedInAlice)

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Len(t, database.ran, 1)
	assert.Contains(t, database.ran[0].SQL, `ON CONFLICT ("id") DO UPDATE`)
}
