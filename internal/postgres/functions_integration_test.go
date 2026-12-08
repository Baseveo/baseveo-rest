//go:build integration

package postgres_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Functions are created by the test owner; execution is revoked from PUBLIC so each test
// grants exactly what it needs, as a project should.
const functionFixture = `
CREATE TYPE integration.pair AS (left_value int, right_value int);

CREATE FUNCTION integration.add_todo(title text, tags text[] DEFAULT '{}') RETURNS integration.todos
    LANGUAGE sql AS $$ INSERT INTO integration.todos (title) VALUES (title || ' (' || cardinality(tags) || ')') RETURNING * $$;
CREATE FUNCTION integration.my_todos() RETURNS SETOF integration.todos
    LANGUAGE sql STABLE AS $$ SELECT * FROM integration.todos ORDER BY id $$;
CREATE FUNCTION integration.double(value int) RETURNS int LANGUAGE sql AS $$ SELECT value * 2 $$;
CREATE FUNCTION integration.double(value int, factor int) RETURNS int LANGUAGE sql AS $$ SELECT value * factor $$;
CREATE FUNCTION integration.nothing() RETURNS void LANGUAGE sql AS $$ SELECT $$;
CREATE FUNCTION integration.split(whole int, OUT half int, OUT rest int) LANGUAGE sql AS $$ SELECT whole / 2, whole % 2 $$;
CREATE FUNCTION integration.echo(document jsonb) RETURNS jsonb LANGUAGE sql AS $$ SELECT document $$;
CREATE FUNCTION integration.refuse() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'not today'; END $$;
CREATE FUNCTION integration.charge() RETURNS int LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402', DETAIL = 'The balance is 0.', HINT = 'Top up the account.';
END $$;
CREATE FUNCTION integration.charge_with_reason() RETURNS int LANGUAGE plpgsql AS $$ BEGIN
	RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402',
		DETAIL = '{"reason": "insufficient_credit", "detail": "The balance is 0."}', HINT = 'Top up the account.';
END $$;
CREATE FUNCTION integration.succeed_loudly() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'odd' USING ERRCODE = 'PT200'; END $$;
CREATE FUNCTION integration.unnamed(int) RETURNS int LANGUAGE sql AS $$ SELECT $1 $$;
CREATE FUNCTION integration.secret() RETURNS text LANGUAGE sql AS $$ SELECT 'hidden' $$;
CREATE FUNCTION integration.numbers(up_to int) RETURNS TABLE (value int, label text, data jsonb)
    LANGUAGE sql STABLE AS $$ SELECT n, 'n' || n, jsonb_build_object('even', n % 2 = 0) FROM generate_series(1, up_to) AS n $$;
CREATE FUNCTION integration.total(VARIADIC numbers int[]) RETURNS int LANGUAGE sql AS $$ SELECT sum(n)::int FROM unnest(numbers) AS n $$;
CREATE FUNCTION integration.echo_body(jsonb) RETURNS jsonb LANGUAGE sql AS $$ SELECT $1 $$;
CREATE FUNCTION integration.shout(text) RETURNS text LANGUAGE sql AS $$ SELECT upper($1) $$;
CREATE FUNCTION integration.size(bytea) RETURNS int LANGUAGE sql AS $$ SELECT length($1) $$;

REVOKE EXECUTE ON ALL FUNCTIONS IN SCHEMA integration FROM PUBLIC;
GRANT EXECUTE ON FUNCTION integration.add_todo, integration.my_todos TO authenticated;
GRANT EXECUTE ON FUNCTION integration.double(int), integration.double(int, int), integration.nothing,
    integration.split, integration.echo, integration.refuse, integration.unnamed, integration.charge, integration.charge_with_reason, integration.succeed_loudly,
    integration.numbers, integration.total, integration.echo_body, integration.shout, integration.size TO anon;
`

func newFunctionClient(t *testing.T) client {
	t.Helper()
	return newClient(t, functionFixture)
}

func TestFunctionsRunAsTheCallerUnderRowLevelSecurity(t *testing.T) {
	functions := newFunctionClient(t)
	asAlice := functions.as("authenticated", alice)
	asBob := functions.as("authenticated", bob)

	added := asAlice(http.MethodPost, "/rpc/add_todo", `{"title":"milk","tags":["a","b"]}`)
	asBob(http.MethodPost, "/rpc/add_todo", `{"title":"eggs"}`)

	require.Equal(t, http.StatusOK, added.Code, added.Body.String())
	assert.Contains(t, added.Body.String(), `"title":"milk (2)"`)
	mine := asAlice(http.MethodPost, "/rpc/my_todos", "")
	assert.Equal(t, []string{"milk (2)"}, titles(t, mine))
}

func TestAFunctionSetsTheHTTPStatusOfItsError(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")

	recorder := asAnon(http.MethodPost, "/rpc/charge", ``)

	assert.Equal(t, http.StatusPaymentRequired, recorder.Code)
	assert.JSONEq(t, `{
		"error": "payment_required",
		"reason": "raise_exception",
		"message": "no credit left",
		"code": "PT402",
		"detail": "The balance is 0.",
		"hint": "Top up the account."
	}`, recorder.Body.String())
}

func TestAFunctionNamesTheReasonOfItsError(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")

	recorder := asAnon(http.MethodPost, "/rpc/charge_with_reason", ``)

	assert.Equal(t, http.StatusPaymentRequired, recorder.Code)
	assert.JSONEq(t, `{
		"error": "payment_required",
		"reason": "insufficient_credit",
		"message": "no credit left",
		"code": "PT402",
		"detail": "The balance is 0.",
		"hint": "Top up the account."
	}`, recorder.Body.String())
}

func TestAStatusOutsideTheErrorRangeIsAnInternalError(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")

	recorder := asAnon(http.MethodPost, "/rpc/succeed_loudly", ``)

	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "odd")
}

func TestFunctionResultsKeepTheirShape(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")
	tests := []struct {
		name     string
		target   string
		body     string
		expected string
	}{
		{name: "scalar", target: "/rpc/double", body: `{"value":21}`, expected: `42`},
		{name: "overload chosen by argument names", target: "/rpc/double", body: `{"value":2,"factor":5}`, expected: `10`},
		{name: "void", target: "/rpc/nothing", body: ``, expected: `null`},
		{name: "OUT parameters as an object", target: "/rpc/split", body: `{"whole":7}`, expected: `{"half":3,"rest":1}`},
		{name: "JSON argument", target: "/rpc/echo", body: `{"document":{"a":[1,2]}}`, expected: `{"a":[1,2]}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAnon(http.MethodPost, test.target, test.body)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}
}

func TestFunctionCallsAreRefusedWhereTheyShouldBe(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")
	tests := []struct {
		name         string
		target       string
		body         string
		expectedCode int
		expectedText string
	}{
		{name: "no EXECUTE grant", target: "/rpc/secret", body: ``, expectedCode: http.StatusForbidden, expectedText: "permission_denied"},
		{name: "granted to another role", target: "/rpc/my_todos", body: ``, expectedCode: http.StatusForbidden, expectedText: "permission_denied"},
		{name: "raised exception", target: "/rpc/refuse", body: ``, expectedCode: http.StatusBadRequest, expectedText: "not today"},
		{name: "unnamed argument", target: "/rpc/unnamed", body: `{}`, expectedCode: http.StatusNotFound, expectedText: "not_found"},
		{name: "function of another schema", target: "/rpc/user_id", body: ``, expectedCode: http.StatusNotFound, expectedText: "not_found"},
		{name: "value of the wrong type", target: "/rpc/double", body: `{"value":"many"}`, expectedCode: http.StatusBadRequest, expectedText: "invalid_input"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAnon(http.MethodPost, test.target, test.body)

			assert.Equal(t, test.expectedCode, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), test.expectedText)
		})
	}
}

func TestGetCallsReadWithoutWriting(t *testing.T) {
	functions := newFunctionClient(t)
	asAnon := functions.as("anon", "")
	asAlice := functions.as("authenticated", alice)

	doubled := asAnon(http.MethodGet, "/rpc/double?value=21", "")
	written := asAlice(http.MethodGet, "/rpc/add_todo?title=milk", "")

	require.Equal(t, http.StatusOK, doubled.Code, doubled.Body.String())
	assert.JSONEq(t, `42`, doubled.Body.String())
	assert.Equal(t, http.StatusMethodNotAllowed, written.Code, written.Body.String())
	assert.Equal(t, http.MethodPost, written.Header().Get("Allow"))
	assert.Contains(t, written.Body.String(), `"reason":"read_only_sql_transaction"`)
	assert.Empty(t, titles(t, asAlice(http.MethodPost, "/rpc/my_todos", "")))
}

func TestRowsOfAFunctionAreFilteredOrderedAndCounted(t *testing.T) {
	asAnon := newFunctionClient(t).as("anon", "")
	tests := []struct {
		name          string
		method        string
		target        string
		body          string
		expected      string
		expectedRange string
	}{
		{
			name: "GET with select, filter, order and limit", method: http.MethodGet,
			target:   "/rpc/numbers?up_to=6&select=value&value=gt.2&order=value.desc&limit=2",
			expected: `[{"value":6},{"value":5}]`, expectedRange: "0-1/*",
		},
		{
			name: "POST with filters in the query string", method: http.MethodPost, body: `{"up_to":4}`,
			target:   "/rpc/numbers?select=label,even:data->even&data->>even=eq.true",
			expected: `[{"label":"n2","even":true},{"label":"n4","even":true}]`, expectedRange: "0-1/*",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAnon(test.method, test.target, test.body)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
			assert.Equal(t, test.expectedRange, recorder.Header().Get("Content-Range"))
		})
	}
}

func TestRowsOfAFunctionCanBeCountedExactly(t *testing.T) {
	client := newFunctionClient(t)

	recorder := client.withHeaders("anon", "", map[string]string{"Prefer": "count=exact"})(http.MethodGet, "/rpc/numbers?up_to=10&value=lte.7&limit=3", "")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "0-2/7", recorder.Header().Get("Content-Range"))
}

func TestVariadicAndUnnamedArgumentsAreCalled(t *testing.T) {
	client := newFunctionClient(t)
	asAnon := client.as("anon", "")
	tests := []struct {
		name        string
		method      string
		target      string
		body        string
		contentType string
		expected    string
	}{
		{name: "variadic by GET", method: http.MethodGet, target: "/rpc/total?numbers=1&numbers=2&numbers=3", expected: `6`},
		{name: "variadic by POST", method: http.MethodPost, target: "/rpc/total", body: `{"numbers":[4,5]}`, expected: `9`},
		{name: "unnamed jsonb", method: http.MethodPost, target: "/rpc/echo_body", body: `[1,{"a":2}]`, expected: `[1,{"a":2}]`},
		{name: "unnamed text", method: http.MethodPost, target: "/rpc/shout", body: `hello`, contentType: "text/plain", expected: `"HELLO"`},
		{name: "unnamed bytea", method: http.MethodPost, target: "/rpc/size", body: "\x00\x01", contentType: "application/octet-stream", expected: `2`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var recorder *httptest.ResponseRecorder
			if test.contentType == "" {
				recorder = asAnon(test.method, test.target, test.body)
			} else {
				recorder = client.withHeaders("anon", "", map[string]string{"Content-Type": test.contentType})(test.method, test.target, test.body)
			}

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}
}
