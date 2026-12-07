package tables_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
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
		{name: "a single object", accept: "application/vnd.pgrst.object+json"},
		{name: "JSON ruled out", accept: "application/json;q=0, */*"},
		{name: "everything ruled out", accept: "*/*;q=0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, http.MethodGet, "/todos", "", withHeader("Accept", test.accept))

			assert.Equal(t, http.StatusNotAcceptable, recorder.Code)
			assert.JSONEq(t, `{"error":"not_acceptable","reason":"unsupported_media_type","parameter":"Accept",
				"message":"responses are only JSON: send Accept: application/json, or no Accept header",
				"expected":["application/json"]}`, recorder.Body.String())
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
		name     string
		prefer   string
		expected string
	}{
		{name: "no rows back", prefer: "return=minimal", expected: "return=minimal"},
		{name: "count", prefer: "return=representation, count=exact", expected: "count=exact"},
		{name: "upsert", prefer: "resolution=merge-duplicates", expected: "resolution=merge-duplicates"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &fakeDatabase{result: `[]`}

			recorder := serve(t, database, http.MethodPost, "/todos", `{"title":"milk"}`, withHeader("Prefer", test.prefer))

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.JSONEq(t, `{"error":"invalid_query","reason":"unsupported_preference","parameter":"Prefer",
				"message":"preference \"`+test.expected+`\" is not supported; rest always answers with the rows concerned",
				"expected":["return=representation"]}`, recorder.Body.String())
			assert.Empty(t, database.ran)
		})
	}
}
