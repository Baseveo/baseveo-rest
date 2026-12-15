//go:build integration

package postgres_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const profilesFixture = `
CREATE TABLE integration.profiles (
    user_id uuid PRIMARY KEY DEFAULT baseveo.user_id(),
    nickname text NOT NULL CONSTRAINT nickname_length CHECK (length(nickname) >= 3),
    email text
);
CREATE UNIQUE INDEX profiles_email_unique ON integration.profiles (email);
GRANT SELECT, INSERT ON integration.profiles TO authenticated, service_role;

CREATE FUNCTION integration.add_profile(nickname text) RETURNS void
    LANGUAGE plpgsql AS $$
    BEGIN
        RAISE EXCEPTION 'nickname % is reserved', nickname
            USING DETAIL = 'Reserved nicknames belong to the team.', HINT = 'Pick another nickname.';
    END $$;
GRANT EXECUTE ON FUNCTION integration.add_profile(text) TO authenticated;
`

func decodeError(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded), recorder.Body.String())
	return decoded
}

func TestUniqueViolationsNameTheIndexAndItsColumnsWithoutQuotingTheRow(t *testing.T) {
	client := newClient(t, profilesFixture)
	require.Equal(t, http.StatusCreated, client.as("authenticated", alice)(http.MethodPost, "/profiles", `{"nickname":"alice","email":"shared@example.com"}`).Code)

	recorder := client.as("authenticated", bob)(http.MethodPost, "/profiles", `{"nickname":"bobby","email":"shared@example.com"}`)

	assert.Equal(t, http.StatusConflict, recorder.Code)
	body := decodeError(t, recorder)
	assert.Equal(t, "conflict", body["error"])
	assert.Equal(t, "unique_violation", body["reason"])
	assert.Equal(t, "23505", body["code"])
	assert.Equal(t, "profiles", body["table"])
	assert.Equal(t, "profiles_email_unique", body["constraint"])
	assert.Equal(t, []any{"email"}, body["columns"])
	assert.NotContains(t, body, "detail")
}

func TestTheServiceRoleSeesTheValuesBehindAViolation(t *testing.T) {
	client := newClient(t, profilesFixture)
	asService := client.as("service_role", "")
	require.Equal(t, http.StatusCreated, asService(http.MethodPost, "/profiles", `{"user_id":"`+alice+`","nickname":"alice","email":"shared@example.com"}`).Code)

	recorder := asService(http.MethodPost, "/profiles", `{"user_id":"`+bob+`","nickname":"bobby","email":"shared@example.com"}`)

	assert.Equal(t, http.StatusConflict, recorder.Code)
	assert.Equal(t, "Key (email)=(shared@example.com) already exists.", decodeError(t, recorder)["detail"])
}

func TestCheckAndNotNullViolationsNameTheColumn(t *testing.T) {
	client := newClient(t, profilesFixture)
	asAlice := client.as("authenticated", alice)
	tests := []struct {
		name     string
		body     string
		expected map[string]any
	}{
		{
			name: "check violation",
			body: `{"nickname":"al"}`,
			expected: map[string]any{
				"reason": "check_violation", "code": "23514", "table": "profiles",
				"constraint": "nickname_length", "columns": []any{"nickname"},
			},
		},
		{
			name:     "not null violation",
			body:     `{"email":"alice@example.com"}`,
			expected: map[string]any{"reason": "not_null_violation", "code": "23502", "table": "profiles", "column": "nickname"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAlice(http.MethodPost, "/profiles", test.body)

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			body := decodeError(t, recorder)
			for field, value := range test.expected {
				assert.Equal(t, value, body[field], field)
			}
			assert.NotContains(t, body, "detail")
		})
	}
}

func TestFunctionsRaiseErrorsWithTheirDetailAndHint(t *testing.T) {
	client := newClient(t, profilesFixture)

	recorder := client.as("authenticated", alice)(http.MethodPost, "/rpc/add_profile", `{"nickname":"admin"}`)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.JSONEq(t, `{
		"error": "invalid_input",
		"reason": "raise_exception",
		"message": "nickname admin is reserved",
		"code": "P0001",
		"detail": "Reserved nicknames belong to the team.",
		"hint": "Pick another nickname."
	}`, recorder.Body.String())
}

func TestValuesOfTheWrongTypeNameTheCondition(t *testing.T) {
	client := newClient(t)

	recorder := client.as("authenticated", alice)(http.MethodGet, "/todos?priority=eq.high", "")

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	body := decodeError(t, recorder)
	assert.Equal(t, "invalid_text_representation", body["reason"])
	assert.Equal(t, "22P02", body["code"])
}

func TestUnknownNamesComeWithTheClosestExistingOne(t *testing.T) {
	client := newClient(t, profilesFixture)
	asAlice := client.as("authenticated", alice)
	tests := []struct {
		name       string
		method     string
		target     string
		suggestion string
	}{
		{name: "table", method: http.MethodGet, target: "/profile", suggestion: "profiles"},
		{name: "function", method: http.MethodPost, target: "/rpc/add_profiles", suggestion: "add_profile"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAlice(test.method, test.target, `{}`)

			assert.Equal(t, http.StatusNotFound, recorder.Code)
			assert.Equal(t, test.suggestion, decodeError(t, recorder)["suggestion"])
		})
	}
}

const hiddenNamesFixture = `
CREATE TABLE integration.payroll (id bigint PRIMARY KEY, salary integer);
GRANT SELECT (id) ON integration.payroll TO authenticated;

CREATE FUNCTION integration.raise_salary() RETURNS void LANGUAGE sql AS 'SELECT';
REVOKE EXECUTE ON FUNCTION integration.raise_salary() FROM PUBLIC;
`

func TestNamesTheCallerCannotUseAreNeverSuggested(t *testing.T) {
	client := newClient(t, hiddenNamesFixture)
	tests := []struct {
		name   string
		role   string
		method string
		target string
		status int
	}{
		{name: "table without any privilege", role: "anon", method: http.MethodGet, target: "/payrol", status: http.StatusNotFound},
		{name: "function without EXECUTE", role: "authenticated", method: http.MethodPost, target: "/rpc/raise_salaries", status: http.StatusNotFound},
		{name: "column without any privilege", role: "authenticated", method: http.MethodGet, target: "/payroll?select=salry", status: http.StatusBadRequest},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := client.as(test.role, alice)(test.method, test.target, `{}`)

			assert.Equal(t, test.status, recorder.Code)
			assert.NotContains(t, decodeError(t, recorder), "suggestion")
		})
	}
}

func TestAColumnTheCallerMayUseIsStillSuggested(t *testing.T) {
	client := newClient(t, hiddenNamesFixture)

	recorder := client.as("authenticated", alice)(http.MethodGet, "/payroll?select=idd", "")

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Equal(t, "id", decodeError(t, recorder)["suggestion"])
}

// resetRoleFixture is a project's function that leaves the caller's role: it returns to the
// login role requests run from, which cannot read what only the owner may.
const resetRoleFixture = `
CREATE TABLE integration.owner_secrets (value text);
INSERT INTO integration.owner_secrets VALUES ('owner only');

CREATE FUNCTION integration.role_after_reset() RETURNS text LANGUAGE plpgsql AS $$
    BEGIN
        RESET ROLE;
        RETURN current_user;
    END $$;
CREATE FUNCTION integration.secret_after_reset() RETURNS text LANGUAGE plpgsql AS $$
    BEGIN
        RESET ROLE;
        RETURN (SELECT value FROM integration.owner_secrets LIMIT 1);
    END $$;
GRANT EXECUTE ON FUNCTION integration.role_after_reset(), integration.secret_after_reset() TO anon;
`

func TestResetRoleInAFunctionReturnsToTheLoginRoleOnly(t *testing.T) {
	client := newClient(t, resetRoleFixture)

	recorder := client.as("anon", "")(http.MethodPost, "/rpc/role_after_reset", `{}`)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `"`+testLoginRole+`"`, recorder.Body.String())
}

func TestResetRoleInAFunctionCannotReadWhatOnlyTheOwnerMay(t *testing.T) {
	client := newClient(t, resetRoleFixture)

	recorder := client.as("anon", "")(http.MethodPost, "/rpc/secret_after_reset", `{}`)

	assert.Equal(t, http.StatusForbidden, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "owner only")
}
