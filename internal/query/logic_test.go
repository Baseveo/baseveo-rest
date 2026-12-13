package query_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

func TestLogicalFiltersCombineConditions(t *testing.T) {
	tests := []struct {
		name              string
		rawQuery          string
		expectedWhere     string
		expectedArguments []any
	}{
		{
			name:              "or",
			rawQuery:          "or=(id.lt.3,id.gt.8)",
			expectedWhere:     `WHERE ("id" < CAST($1::text AS bigint) OR "id" > CAST($2::text AS bigint))`,
			expectedArguments: []any{"3", "8"},
		},
		{
			name:              "nested and, with is and a negated filter",
			rawQuery:          "or=(id.lt.3,and(title.not.eq.milk,done.is.false))",
			expectedWhere:     `WHERE ("id" < CAST($1::text AS bigint) OR (NOT ("title" = CAST($2::text AS text)) AND "done" IS FALSE))`,
			expectedArguments: []any{"3", "milk"},
		},
		{
			name:              "negated group",
			rawQuery:          "not.or=(done.is.true,title.eq.milk)",
			expectedWhere:     `WHERE NOT ("done" IS TRUE OR "title" = CAST($1::text AS text))`,
			expectedArguments: []any{"milk"},
		},
		{
			name:              "quoted value with a comma and a parenthesis",
			rawQuery:          `or=(title.eq."milk, eggs (2)",title.eq.bread)`,
			expectedWhere:     `WHERE ("title" = CAST($1::text AS text) OR "title" = CAST($2::text AS text))`,
			expectedArguments: []any{"milk, eggs (2)", "bread"},
		},
		{
			name:              "quoted value with escaped quotes and backslashes",
			rawQuery:          `or=(title.eq."a \"b\", (c\\",title.not.eq.c)`,
			expectedWhere:     `WHERE ("title" = CAST($1::text AS text) OR NOT ("title" = CAST($2::text AS text)))`,
			expectedArguments: []any{`a "b", (c\`, "c"},
		},
		{
			name:              "quoted pattern: the quotes' escapes, then those of like",
			rawQuery:          `or=(title.like."*\\*, 100%25",id.in.(1,2))`,
			expectedWhere:     `WHERE ("title"::text LIKE $1::text ESCAPE '\' OR "id" = ANY(CAST($2::text[] AS bigint[])))`,
			expectedArguments: []any{`%*, 100\%`, []string{"1", "2"}},
		},
		{
			name:              "in list with an escaped quote inside a group",
			rawQuery:          `or=(title.in.("a\",b",c),id.eq.1)`,
			expectedWhere:     `WHERE ("title" = ANY(CAST($1::text[] AS text[])) OR "id" = CAST($2::text AS bigint))`,
			expectedArguments: []any{[]string{`a",b`, "c"}, "1"},
		},
		{
			name:              "in list inside a group, with other filters",
			rawQuery:          "and=(id.in.(1,2),done.is.false)&title=eq.milk",
			expectedWhere:     `WHERE ("id" = ANY(CAST($1::text[] AS bigint[])) AND "done" IS FALSE) AND "title" = CAST($2::text AS text)`,
			expectedArguments: []any{[]string{"1", "2"}, "milk"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := query.BuildRead(todos, parameters(t, test.rawQuery), maxRows, query.Options{})

			require.NoError(t, err)
			assert.Contains(t, statement.SQL, `"public"."todos" `+test.expectedWhere+` LIMIT`)
			assert.Equal(t, append(test.expectedArguments, maxRows, 0), statement.Arguments)
		})
	}
}

func TestLogicalFilterErrorsPointIntoTheParameter(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
		expected query.Error
	}{
		{
			name: "unknown column", rawQuery: "or=(id.eq.1,titel.eq.x)",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Message: `unknown column "titel" in or`, Parameter: "or", Position: 10, Suggestion: "title"},
		},
		{
			name: "unknown operator", rawQuery: "or=(id.eq.1,id.zz.2)",
			expected: query.Error{
				Reason: query.ReasonUnknownOperator, Message: `unknown operator "zz"`, Parameter: "or", Position: 13,
				Expected: []string{"eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts"},
			},
		},
		{
			name: "no parentheses", rawQuery: "or=id.eq.1",
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: "or expects a list of filters such as (id.eq.1,id.eq.2)", Parameter: "or", Position: 1, Expected: []string{"("}},
		},
		{
			name: "unclosed", rawQuery: "and=(id.eq.1,done.is.true",
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: "the list of filters is not closed", Parameter: "and", Position: 22, Expected: []string{",", ")"}},
		},
		{
			name: "unknown escape", rawQuery: `or=(id.eq.1,title.not.eq."é\n")`,
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: `in double quotes, a backslash must be followed by " or \`, Parameter: "or", Position: 25, Expected: []string{`\"`, `\\`}},
		},
		{
			name: "escaped closing quote", rawQuery: `or=(title.eq."a\")`,
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: "the list of filters is not closed", Parameter: "or", Position: 16, Expected: []string{",", ")"}},
		},
		{
			name: "empty", rawQuery: "or=()",
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: "a filter must look like column.operator.value", Parameter: "or", Position: 2},
		},
		{
			name: "text after the list", rawQuery: "or=(id.eq.1)x",
			expected: query.Error{Reason: query.ReasonMalformedLogicalFilter, Message: "unexpected text after the list of filters", Parameter: "or", Position: 10},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(todos, parameters(t, test.rawQuery), maxRows, query.Options{})

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
		})
	}
}
