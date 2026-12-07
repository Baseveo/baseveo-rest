package query_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/query"
)

var (
	authorKey   = query.ForeignKey{Name: "posts_author_id_fkey", Table: "posts", Columns: []string{"author_id"}, ReferencedTable: "users", ReferencedColumns: []string{"id"}}
	reviewerKey = query.ForeignKey{Name: "posts_reviewer_id_fkey", Table: "posts", Columns: []string{"reviewer_id"}, ReferencedTable: "users", ReferencedColumns: []string{"id"}}
	commentKey  = query.ForeignKey{Name: "comments_post_id_fkey", Table: "comments", Columns: []string{"post_id"}, ReferencedTable: "posts", ReferencedColumns: []string{"id"}}
	taggedPost  = query.ForeignKey{Name: "post_tags_post_id_fkey", Table: "post_tags", Columns: []string{"post_id"}, ReferencedTable: "posts", ReferencedColumns: []string{"id"}}
	taggedTag   = query.ForeignKey{Name: "post_tags_tag_id_fkey", Table: "post_tags", Columns: []string{"tag_id"}, ReferencedTable: "tags", ReferencedColumns: []string{"id"}}
	profileKey  = query.ForeignKey{Name: "profiles_user_id_fkey", Table: "profiles", Columns: []string{"user_id"}, ReferencedTable: "users", ReferencedColumns: []string{"id"}}
)

// blogTables is a schema with every kind of relationship: posts belong to two users (author and
// reviewer), have comments, and have tags through post_tags; a user has one profile.
var blogTables = map[string]query.Table{
	"users": {
		Schema: "public", Name: "users", Columns: []query.Column{{Name: "id", Type: "bigint"}, {Name: "email", Type: "text"}},
		PrimaryKey: []string{"id"}, UniqueKeys: [][]string{{"id"}}, ForeignKeys: []query.ForeignKey{authorKey, reviewerKey, profileKey},
	},
	"posts": {
		Schema: "public", Name: "posts",
		Columns: []query.Column{
			{Name: "id", Type: "bigint"}, {Name: "title", Type: "text"}, {Name: "author_id", Type: "bigint"}, {Name: "reviewer_id", Type: "bigint"},
		},
		PrimaryKey: []string{"id"}, UniqueKeys: [][]string{{"id"}}, ForeignKeys: []query.ForeignKey{authorKey, reviewerKey, commentKey, taggedPost},
	},
	"comments": {
		Schema: "public", Name: "comments",
		Columns: []query.Column{
			{Name: "id", Type: "bigint"}, {Name: "post_id", Type: "bigint"}, {Name: "body", Type: "text"}, {Name: "approved", Type: "boolean"},
		},
		PrimaryKey: []string{"id"}, UniqueKeys: [][]string{{"id"}}, ForeignKeys: []query.ForeignKey{commentKey},
	},
	"tags": {
		Schema: "public", Name: "tags", Columns: []query.Column{{Name: "id", Type: "bigint"}, {Name: "name", Type: "text"}},
		PrimaryKey: []string{"id"}, UniqueKeys: [][]string{{"id"}}, ForeignKeys: []query.ForeignKey{taggedTag},
	},
	"post_tags": {
		Schema: "public", Name: "post_tags", Columns: []query.Column{{Name: "post_id", Type: "bigint"}, {Name: "tag_id", Type: "bigint"}},
		PrimaryKey: []string{"post_id", "tag_id"}, UniqueKeys: [][]string{{"post_id", "tag_id"}}, ForeignKeys: []query.ForeignKey{taggedPost, taggedTag},
	},
	"profiles": {
		Schema: "public", Name: "profiles", Columns: []query.Column{{Name: "user_id", Type: "bigint"}, {Name: "bio", Type: "text"}},
		PrimaryKey: []string{"user_id"}, UniqueKeys: [][]string{{"user_id"}}, ForeignKeys: []query.ForeignKey{profileKey},
	},
}

var errNoSuchTable = errors.New("no such table")

func withRelations() query.Options {
	return query.Options{Related: func(name string) (query.Table, error) {
		table, found := blogTables[name]
		if !found {
			return query.Table{}, errNoSuchTable
		}
		return table, nil
	}}
}

func readBlog(t *testing.T, table, rawQuery string) query.Statement {
	t.Helper()
	statement, err := query.BuildRead(blogTables[table], parameters(t, rawQuery), maxRows, withRelations())
	require.NoError(t, err)
	return statement
}

func TestAManyToOneRelationIsAnObject(t *testing.T) {
	statement := readBlog(t, "posts", "select=title,author:users!author_id(email)")

	assert.Equal(t,
		`SELECT coalesce(json_agg(selected), '[]'::json)::text, count(*) FROM (SELECT "title", `+
			`(SELECT row_to_json("e1_row") FROM (SELECT "e1"."email" FROM "public"."users" AS "e1" WHERE "e1"."id" = "public"."posts"."author_id") AS "e1_row") AS "author" `+
			`FROM "public"."posts" LIMIT $1 OFFSET $2) AS selected`,
		statement.SQL)
}

func TestAOneToManyRelationIsAnArrayWithItsOwnFiltersOrderAndLimit(t *testing.T) {
	statement := readBlog(t, "posts", "select=id,comments(body)&comments.approved=is.true&comments.order=id.desc&comments.limit=5")

	assert.Contains(t, statement.SQL,
		`(SELECT coalesce(json_agg("e1_row"), '[]'::json) FROM (SELECT "e1"."body" FROM "public"."comments" AS "e1" `+
			`WHERE "e1"."post_id" = "public"."posts"."id" AND "e1"."approved" IS TRUE ORDER BY "e1"."id" DESC LIMIT $1) AS "e1_row") AS "comments"`)
	assert.Equal(t, []any{5, maxRows, 0}, statement.Arguments)
}

func TestAManyToManyRelationGoesThroughItsJunctionTable(t *testing.T) {
	statement := readBlog(t, "posts", "select=title,tags(name)")

	assert.Contains(t, statement.SQL,
		`(SELECT coalesce(json_agg("e1_row"), '[]'::json) FROM (SELECT "e1"."name" FROM "public"."tags" AS "e1" `+
			`JOIN "public"."post_tags" AS "j1" ON "j1"."tag_id" = "e1"."id" WHERE "j1"."post_id" = "public"."posts"."id") AS "e1_row") AS "tags"`)
}

func TestAOneToOneRelationIsAnObject(t *testing.T) {
	statement := readBlog(t, "users", "select=email,profiles(*)")

	assert.Contains(t, statement.SQL,
		`(SELECT row_to_json("e1_row") FROM (SELECT "e1".* FROM "public"."profiles" AS "e1" WHERE "e1"."user_id" = "public"."users"."id") AS "e1_row") AS "profiles"`)
}

func TestRelationsNest(t *testing.T) {
	statement := readBlog(t, "users", "select=email,posts!author_id(title,comments(body))&posts.comments.approved=is.true")

	assert.Contains(t, statement.SQL, `FROM "public"."comments" AS "e2" WHERE "e2"."post_id" = "e1"."id" AND "e2"."approved" IS TRUE`)
}

func TestAnInnerRelationFiltersTheRowsRead(t *testing.T) {
	read := query.Options{Related: withRelations().Related, Count: query.CountExact}

	statement, err := query.BuildRead(blogTables["posts"], parameters(t, "select=title,author:users!author_id!inner(email)&author.email=eq.alice@example.com"), maxRows, read)

	require.NoError(t, err)
	assert.Contains(t, statement.SQL,
		`FROM "public"."posts" WHERE EXISTS (SELECT 1 FROM "public"."users" AS "e2" WHERE "e2"."id" = "public"."posts"."author_id" AND "e2"."email" = CAST($2::text AS text)) LIMIT`)
	require.NotNil(t, statement.Count)
	assert.Equal(t,
		` FROM "public"."posts" WHERE EXISTS (SELECT 1 FROM "public"."users" AS "e1" WHERE "e1"."id" = "public"."posts"."author_id" AND "e1"."email" = CAST($1::text AS text))`,
		statement.Count.Source)
	assert.Equal(t, []any{"alice@example.com"}, statement.Count.Arguments)
}

func TestRelationErrorsSayWhatToFix(t *testing.T) {
	tests := []struct {
		name     string
		table    string
		rawQuery string
		expected query.Error
	}{
		{
			name: "two foreign keys to the same table", table: "posts", rawQuery: "select=*,users(email)",
			expected: query.Error{
				Reason: query.ReasonAmbiguousRelationship, Parameter: "select", Position: 3,
				Message:  `posts and users are related in more than one way: name the foreign key, for example users!posts_author_id_fkey`,
				Expected: []string{"users!posts_author_id_fkey", "users!posts_reviewer_id_fkey"},
			},
		},
		{
			name: "no relationship", table: "posts", rawQuery: "select=*,coments(body)",
			expected: query.Error{
				Reason: query.ReasonUnknownRelationship, Parameter: "select", Position: 3, Suggestion: "comments",
				Message: `no relationship between posts and coments: relationships come from foreign keys`,
			},
		},
		{
			name: "unknown column in a relation", table: "posts", rawQuery: "select=*,comments(secret)",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Parameter: "select", Position: 12, Message: `unknown column "secret" in select`},
		},
		{
			name: "filter on an unknown column of a relation", table: "posts", rawQuery: "select=*,comments(*)&comments.secret=eq.1",
			expected: query.Error{Reason: query.ReasonUnknownColumn, Parameter: "comments.secret", Message: `unknown column "secret"`},
		},
		{
			name: "unclosed parenthesis", table: "posts", rawQuery: "select=*,comments(body",
			expected: query.Error{Reason: query.ReasonMalformedSelect, Parameter: "select", Position: 16, Message: "the column list is not closed", Expected: []string{",", ")"}},
		},
		{
			name: "hint on a column", table: "posts", rawQuery: "select=title!inner",
			expected: query.Error{Reason: query.ReasonMalformedSelect, Parameter: "select", Position: 6, Message: `"!" only follows a relationship, such as users!inner(email)`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := query.BuildRead(blogTables[test.table], parameters(t, test.rawQuery), maxRows, withRelations())

			var queryError *query.Error
			require.ErrorAs(t, err, &queryError)
			assert.Equal(t, test.expected, *queryError)
		})
	}
}

func TestARequestMayEmbedAtMostTenRelations(t *testing.T) {
	_, err := query.BuildRead(blogTables["posts"], parameters(t, "select=*,"+
		"a:comments(*),b:comments(*),c:comments(*),d:comments(*),e:comments(*),f:comments(*),g:comments(*),h:comments(*),i:comments(*),j:comments(*),k:comments(*)"),
		maxRows, withRelations())

	var queryError *query.Error
	require.ErrorAs(t, err, &queryError)
	assert.Equal(t, query.ReasonTooManyRelationships, queryError.Reason)
}

func TestAnUpdateSendsItsRowsBackWithTheirRelations(t *testing.T) {
	statement, err := query.BuildUpdate(blogTables["posts"], parameters(t, "id=eq.1&select=title,author:users!author_id(email)"),
		[]byte(`{"title":"New"}`), withRelations())

	require.NoError(t, err)
	assert.Equal(t,
		`WITH updated AS (UPDATE "public"."posts" SET ("title") = (SELECT "title" FROM json_populate_record(NULL::"public"."posts", $1::json)) `+
			`WHERE "id" = CAST($2::text AS bigint) RETURNING "title", "author_id") `+
			`SELECT coalesce(json_agg("written"), '[]'::json)::text, count(*) FROM (SELECT "title", `+
			`(SELECT row_to_json("e1_row") FROM (SELECT "e1"."email" FROM "public"."users" AS "e1" WHERE "e1"."id" = "updated"."author_id") AS "e1_row") AS "author" `+
			`FROM updated) AS "written"`,
		statement.SQL)
}

func TestAnInsertFiltersTheRelationsItSendsBack(t *testing.T) {
	statement, err := query.BuildInsert(blogTables["comments"], parameters(t, "select=body,posts(title)&posts.title=neq.Draft"),
		[]byte(`{"post_id":1,"body":"nice"}`), withRelations())

	require.NoError(t, err)
	assert.Contains(t, statement.SQL, `RETURNING "body", "post_id")`)
	assert.Contains(t, statement.SQL, `WHERE "e1"."id" = "inserted"."post_id" AND "e1"."title" <> CAST($2::text AS text)`)
	assert.Contains(t, statement.SQL, `FROM (SELECT * FROM inserted_1) AS inserted) AS "written"`)
}

func TestAWriteDoesNotFilterItsRowsByARelation(t *testing.T) {
	_, err := query.BuildDelete(blogTables["posts"], parameters(t, "id=eq.1&select=*,comments!inner(*)"), withRelations())

	var queryError *query.Error
	require.ErrorAs(t, err, &queryError)
	assert.Equal(t, query.Error{
		Reason: query.ReasonInnerOnWrite, Parameter: "select", Position: 3,
		Message: "!inner filters the rows read, and a write sends back every row it changed: remove !inner",
	}, *queryError)
}
