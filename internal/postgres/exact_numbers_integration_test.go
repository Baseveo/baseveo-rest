//go:build integration

package postgres_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exactNumbersFixture has every kind of exact number, read through tables, a view, relations
// and functions. The bigint keys are the two signed extremes and two neighbours above 2^53, which
// a JavaScript number cannot tell apart.
const exactNumbersFixture = `
CREATE DOMAIN integration.money_amount AS numeric(14,2);
CREATE DOMAIN integration.amount_list AS numeric[];
CREATE TABLE integration.payments (
    id bigint PRIMARY KEY,
    amount numeric(14,2),
    splits numeric[],
    price integration.money_amount,
    totals integration.amount_list,
    ratio double precision,
    quantity integer,
    data jsonb
);
CREATE TABLE integration.refunds (id integer PRIMARY KEY, payment_id bigint REFERENCES integration.payments (id), amount numeric(14,2));
CREATE VIEW integration.payment_amounts AS SELECT id, amount FROM integration.payments;
INSERT INTO integration.payments VALUES
    (-9223372036854775808, 0.10, '{1.50,NULL}', 19.90, '{2.00,NULL}', 0.5, 3, '{"cost": "12.345678901234567890", "count": 7}'),
    (9223372036854775807, 1000.00, NULL, NULL, NULL, NULL, NULL, NULL),
    (9007199254740993, 9.00, NULL, NULL, NULL, NULL, NULL, NULL),
    (9007199254740994, 10.00, NULL, NULL, NULL, NULL, NULL, NULL);
INSERT INTO integration.refunds VALUES (1, 9007199254740993, 0.10);
GRANT ALL ON integration.payments, integration.refunds, integration.payment_amounts TO anon;

CREATE FUNCTION integration.balance() RETURNS numeric LANGUAGE sql AS $$ SELECT 1234567890.12::numeric $$;
CREATE FUNCTION integration.payment_ids() RETURNS SETOF bigint LANGUAGE sql AS $$ SELECT id FROM integration.payments WHERE id > 9007199254740992 AND id < 9223372036854775807 ORDER BY id $$;
CREATE FUNCTION integration.large_payments() RETURNS TABLE (id bigint, amount numeric) LANGUAGE sql AS $$ SELECT id, amount FROM integration.payments WHERE amount >= 9 ORDER BY amount $$;
CREATE FUNCTION integration.summary(OUT total numeric, OUT label text) LANGUAGE sql AS $$ SELECT 19.90::numeric, 'all' $$;
CREATE FUNCTION integration.split_amounts() RETURNS numeric[] LANGUAGE sql AS $$ SELECT '{0.10,NULL}'::numeric[] $$;
CREATE FUNCTION integration.fee() RETURNS integration.money_amount LANGUAGE sql AS $$ SELECT 0.30::integration.money_amount $$;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA integration TO anon;
`

const smallestKey = "-9223372036854775808"

func TestExactNumbersAreReadAsStrings(t *testing.T) {
	asAnon := newClient(t, exactNumbersFixture).as("anon", "")
	tests := []struct {
		name     string
		target   string
		expected string
	}{
		{
			name:   "listed columns, through domains and arrays, nulls kept",
			target: "/payments?select=id,amount,splits,price,totals,ratio,quantity&id=eq." + smallestKey,
			expected: `[{"id":"-9223372036854775808","amount":"0.10","splits":["1.50",null],"price":"19.90","totals":["2.00",null],` +
				`"ratio":0.5,"quantity":3}]`,
		},
		{
			name:   "every column, JSON documents left alone",
			target: "/payments?id=eq." + smallestKey,
			expected: `[{"id":"-9223372036854775808","amount":"0.10","splits":["1.50",null],"price":"19.90","totals":["2.00",null],` +
				`"ratio":0.5,"quantity":3,"data":{"cost":"12.345678901234567890","count":7}}]`,
		},
		{name: "trailing zeros kept", target: "/payments?select=id,amount&id=eq.9223372036854775807", expected: `[{"id":"9223372036854775807","amount":"1000.00"}]`},
		{name: "null stays null", target: "/payments?select=splits,price&id=eq.9223372036854775807", expected: `[{"splits":null,"price":null}]`},
		{
			name:     "keys above 2^53 stay distinct",
			target:   "/payments?select=id&id=gt.9007199254740992&id=lt.9223372036854775807&order=id",
			expected: `[{"id":"9007199254740993"},{"id":"9007199254740994"}]`,
		},
		{name: "ordered as numbers", target: "/payments?select=amount&amount=in.(9.00,10.00)&order=amount.desc", expected: `[{"amount":"10.00"},{"amount":"9.00"}]`},
		{name: "cast to numeric", target: "/payments?select=cost:data->>cost::numeric&id=eq." + smallestKey, expected: `[{"cost":"12.345678901234567890"}]`},
		{name: "cast to float stays a number", target: "/payments?select=amount::float8&id=eq.9223372036854775807", expected: `[{"amount":1000}]`},
		{name: "view", target: "/payment_amounts?select=id,amount&id=eq." + smallestKey, expected: `[{"id":"-9223372036854775808","amount":"0.10"}]`},
		{
			name:     "embedded relation",
			target:   "/payments?select=amount,refunds(*)&id=eq.9007199254740993",
			expected: `[{"amount":"9.00","refunds":[{"id":1,"payment_id":"9007199254740993","amount":"0.10"}]}]`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAnon(http.MethodGet, test.target, "")

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}
}

func TestExactNumbersAreWrittenFromStringsOrNumbersAndSentBackAsStrings(t *testing.T) {
	client := newClient(t, exactNumbersFixture)
	write := client.withHeaders("anon", "", map[string]string{"Prefer": "return=representation"})
	tests := []struct {
		name     string
		method   string
		target   string
		body     string
		expected string
	}{
		{name: "insert from strings", method: http.MethodPost, target: "/payments?select=id,amount", body: `{"id":"1","amount":"19.90"}`, expected: `[{"id":"1","amount":"19.90"}]`},
		{name: "insert from numbers", method: http.MethodPost, target: "/payments?select=id,amount", body: `{"id":2,"amount":0.10}`, expected: `[{"id":"2","amount":"0.10"}]`},
		{name: "insert, every column", method: http.MethodPost, target: "/payments", body: `{"id":"3","splits":["1.5",null]}`,
			expected: `[{"id":"3","amount":null,"splits":["1.5",null],"price":null,"totals":null,"ratio":null,"quantity":null,"data":null}]`},
		{name: "update", method: http.MethodPatch, target: "/payments?id=eq.9223372036854775807&select=amount", body: `{"amount":"0.30"}`, expected: `[{"amount":"0.30"}]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := write(test.method, test.target, test.body)

			require.Less(t, recorder.Code, 300, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}

	stored := client.as("anon", "")(http.MethodGet, "/payments?select=amount&id=in.(1,2)&order=id", "")
	assert.JSONEq(t, `[{"amount":"19.90"},{"amount":"0.10"}]`, stored.Body.String())
}

func TestFunctionsReturnExactNumbersAsStrings(t *testing.T) {
	asAnon := newClient(t, exactNumbersFixture).as("anon", "")
	tests := []struct {
		name     string
		target   string
		expected string
	}{
		{name: "a numeric value", target: "/rpc/balance", expected: `"1234567890.12"`},
		{name: "a domain over numeric", target: "/rpc/fee", expected: `"0.30"`},
		{name: "a numeric array", target: "/rpc/split_amounts", expected: `["0.10",null]`},
		{name: "a set of bigint values", target: "/rpc/payment_ids", expected: `["9007199254740993","9007199254740994"]`},
		{
			name:     "a table",
			target:   "/rpc/large_payments",
			expected: `[{"id":"9007199254740993","amount":"9.00"},{"id":"9007199254740994","amount":"10.00"},{"id":"9223372036854775807","amount":"1000.00"}]`,
		},
		{name: "OUT parameters", target: "/rpc/summary", expected: `{"total":"19.90","label":"all"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := asAnon(http.MethodPost, test.target, "")

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, test.expected, recorder.Body.String())
		})
	}
}

func TestTheDocumentDescribesExactNumbersAsStrings(t *testing.T) {
	recorder := newClient(t, exactNumbersFixture).as("anon", "")(http.MethodGet, "/", "")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))
	payments := document.Components.Schemas["payments"].Properties
	assert.Equal(t, "string", payments["id"]["type"])
	assert.Equal(t, "^-?[0-9]+$", payments["id"]["pattern"])
	assert.Equal(t, map[string]any{"type": "string", "format": "decimal"}, payments["price"]["anyOf"].([]any)[0])
	assert.Equal(t, map[string]any{"type": "number"}, payments["ratio"]["anyOf"].([]any)[0])
}
