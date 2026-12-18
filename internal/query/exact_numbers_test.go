package query_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

// payments holds every kind of exact number: bigint and numeric columns, a numeric array and a
// domain over numeric, next to types that stay JSON numbers or are left alone.
var payments = query.Table{
	Schema: "public",
	Name:   "payments",
	Columns: []query.Column{
		{Name: "id", Type: "bigint", ExactType: "bigint"},
		{Name: "amount", Type: "numeric(14,2)", ExactType: "numeric"},
		{Name: "splits", Type: "numeric[]", ExactType: "numeric[]"},
		{Name: "price", Type: "money_amount", ExactType: "numeric"},
		{Name: "ratio", Type: "double precision"},
		{Name: "quantity", Type: "integer"},
		{Name: "data", Type: "jsonb"},
	},
	PrimaryKey: []string{"id"},
	UniqueKeys: [][]string{{"id"}},
}

const exactPaymentColumns = `CAST("id" AS text) AS "id", CAST("amount" AS text) AS "amount", CAST("splits" AS text[]) AS "splits", ` +
	`CAST("price" AS text) AS "price", "ratio", "quantity", "data"`

func TestReadWritesExactNumbersAsText(t *testing.T) {
	tests := []struct {
		name            string
		rawQuery        string
		expectedColumns string
	}{
		{name: "every column", rawQuery: "", expectedColumns: exactPaymentColumns},
		{name: "every column by star", rawQuery: "select=*", expectedColumns: exactPaymentColumns},
		{name: "a numeric column", rawQuery: "select=amount", expectedColumns: `CAST("amount" AS text) AS "amount"`},
		{name: "a bigint key", rawQuery: "select=id", expectedColumns: `CAST("id" AS text) AS "id"`},
		{name: "a numeric array", rawQuery: "select=splits", expectedColumns: `CAST("splits" AS text[]) AS "splits"`},
		{name: "a domain over numeric", rawQuery: "select=price", expectedColumns: `CAST("price" AS text) AS "price"`},
		{name: "an alias keeps its name", rawQuery: "select=total:amount", expectedColumns: `CAST("amount" AS text) AS "total"`},
		{name: "floats and integers stay numbers", rawQuery: "select=ratio,quantity", expectedColumns: `"ratio", "quantity"`},
		{name: "a cast to numeric", rawQuery: "select=data->>cost::numeric", expectedColumns: `CAST(CAST("data"->>'cost' AS numeric) AS text) AS "cost"`},
		{name: "a cast to bigint", rawQuery: "select=ratio::bigint", expectedColumns: `CAST(CAST("ratio" AS bigint) AS text) AS "ratio"`},
		{name: "a cast to int8", rawQuery: "select=quantity::int8", expectedColumns: `CAST(CAST("quantity" AS int8) AS text) AS "quantity"`},
		{name: "a cast to decimal", rawQuery: "select=ratio::decimal", expectedColumns: `CAST(CAST("ratio" AS decimal) AS text) AS "ratio"`},
		{name: "a cast to a numeric array", rawQuery: "select=splits::numeric[]", expectedColumns: `CAST(CAST("splits" AS numeric[]) AS text[]) AS "splits"`},
		{name: "a cast to a float stays a number", rawQuery: "select=amount::float8", expectedColumns: `CAST("amount" AS float8) AS "amount"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := query.BuildRead(payments, parameters(t, test.rawQuery), maxRows, query.Options{})

			require.NoError(t, err)
			assert.Equal(t,
				`SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT `+test.expectedColumns+
					` FROM "public"."payments" LIMIT $1 OFFSET $2) AS selected`,
				statement.SQL)
		})
	}
}

func TestReadFiltersAndOrdersExactNumbersAsNumbers(t *testing.T) {
	statement, err := query.BuildRead(payments, parameters(t, "select=amount&amount=gt.9.99&order=amount.desc"), maxRows, query.Options{})

	require.NoError(t, err)
	assert.Equal(t,
		`SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT CAST("amount" AS text) AS "amount" `+
			`FROM "public"."payments" WHERE "amount" > CAST($1::text AS numeric(14,2)) ORDER BY "public"."payments"."amount" DESC LIMIT $2 OFFSET $3) AS selected`,
		statement.SQL)
}

func TestReadWritesExactNumbersOfAnEmbeddedTableAsText(t *testing.T) {
	refundKey := query.ForeignKey{Name: "refunds_payment_id_fkey", Table: "refunds", Columns: []string{"payment_id"}, ReferencedTable: "payments", ReferencedColumns: []string{"id"}}
	paid := payments
	paid.ForeignKeys = []query.ForeignKey{refundKey}
	refunds := query.Table{
		Schema: "public", Name: "refunds",
		Columns: []query.Column{
			{Name: "payment_id", Type: "bigint", ExactType: "bigint"}, {Name: "amount", Type: "numeric", ExactType: "numeric"}, {Name: "reason", Type: "text"},
		},
		ForeignKeys: []query.ForeignKey{refundKey},
	}
	options := query.Options{Related: func(name string) (query.Table, error) {
		if name == "refunds" {
			return refunds, nil
		}
		return query.Table{}, errNoSuchTable
	}}

	statement, err := query.BuildRead(paid, parameters(t, "select=amount,refunds(*)"), maxRows, options)

	require.NoError(t, err)
	assert.Contains(t, statement.SQL,
		`(SELECT coalesce(json_agg("e1_row"), '[]'::json) FROM (SELECT CAST("e1"."payment_id" AS text) AS "payment_id", `+
			`CAST("e1"."amount" AS text) AS "amount", "e1"."reason" FROM "public"."refunds" AS "e1"`)
}

func TestWriteReturnsExactNumbersAsText(t *testing.T) {
	tests := []struct {
		name     string
		build    func() (query.Statement, error)
		expected string
	}{
		{
			name: "insert",
			build: func() (query.Statement, error) {
				return query.BuildInsert(payments, url.Values{}, []byte(`{"amount":"0.10"}`), query.Options{})
			},
			expected: `RETURNING ` + exactPaymentColumns + `)`,
		},
		{
			name: "update with a select",
			build: func() (query.Statement, error) {
				return query.BuildUpdate(payments, url.Values{"id": {"eq.1"}, "select": {"amount"}}, []byte(`{"amount":"19.90"}`), query.Options{})
			},
			expected: `RETURNING CAST("amount" AS text) AS "amount")`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := test.build()

			require.NoError(t, err)
			assert.Contains(t, statement.SQL, test.expected)
		})
	}
}

func TestCallWritesExactNumbersAsText(t *testing.T) {
	tests := []struct {
		name        string
		function    query.Function
		expectedSQL string
	}{
		{
			name:        "a numeric value",
			function:    query.Function{Schema: "public", Name: "balance", ExactType: "numeric"},
			expectedSQL: `SELECT coalesce(to_json(CAST(result AS text)), 'null'::json)::text FROM "public"."balance"() AS result`,
		},
		{
			name:        "a set of bigint values",
			function:    query.Function{Schema: "public", Name: "payment_ids", ReturnsSet: true, ExactType: "bigint"},
			expectedSQL: `SELECT coalesce(json_agg(CAST(result AS text)), '[]'::json)::text FROM "public"."payment_ids"() AS result`,
		},
		{
			name:        "a numeric array",
			function:    query.Function{Schema: "public", Name: "splits", ExactType: "numeric[]"},
			expectedSQL: `SELECT coalesce(to_json(CAST(result AS text[])), 'null'::json)::text FROM "public"."splits"() AS result`,
		},
		{
			name: "one row with OUT columns",
			function: query.Function{Schema: "public", Name: "summary", Columns: []query.Column{
				{Name: "total", Type: "numeric", ExactType: "numeric"}, {Name: "label", Type: "text"},
			}},
			expectedSQL: `SELECT coalesce(to_json("exact"), 'null'::json)::text FROM (SELECT CAST(result."total" AS text) AS "total", result."label" ` +
				`FROM "public"."summary"() AS result) AS "exact"`,
		},
		{
			name: "rows of a table",
			function: query.Function{Schema: "public", Name: "large_payments", ReturnsSet: true, Columns: []query.Column{
				{Name: "id", Type: "bigint", ExactType: "bigint"}, {Name: "ratio", Type: "double precision"},
			}},
			expectedSQL: `SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT CAST("id" AS text) AS "id", "ratio" ` +
				`FROM (SELECT result.* FROM "public"."large_payments"() AS result) AS "large_payments" LIMIT $1 OFFSET $2) AS selected`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := post([]query.Function{test.function}, url.Values{}, "")

			require.NoError(t, err)
			assert.Equal(t, test.expectedSQL, statement.SQL)
		})
	}
}
