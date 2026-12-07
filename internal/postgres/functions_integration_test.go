//go:build integration

package postgres_test

import (
	"net/http"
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

REVOKE EXECUTE ON ALL FUNCTIONS IN SCHEMA integration FROM PUBLIC;
GRANT EXECUTE ON FUNCTION integration.add_todo, integration.my_todos TO authenticated;
GRANT EXECUTE ON FUNCTION integration.double(int), integration.double(int, int), integration.nothing,
    integration.split, integration.echo, integration.refuse, integration.unnamed, integration.charge, integration.charge_with_reason, integration.succeed_loudly TO anon;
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
