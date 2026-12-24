# baseveo-rest

REST API over the tables, views and functions of a Postgres schema. Each request runs with the caller's Postgres role, so row level security (RLS) policies apply.

Part of [Baseveo](https://github.com/Baseveo), an open source backend-as-a-service platform.

## API

The gateway publishes the service under `/rest/v1` and removes this prefix. It also provides the caller's identity in `X-Baseveo-Role` and `X-Baseveo-User-Id`; without it, the service answers 401.

| Method | Effect | Success |
| --- | --- | --- |
| `GET /{table}` | reads rows | 200 |
| `POST /{table}` | inserts a JSON object or an array of objects | 201 |
| `PATCH /{table}?filters` | updates the filtered rows with a JSON object | 200 |
| `DELETE /{table}?filters` | deletes the filtered rows | 200 |
| `POST /rpc/{function}` | calls a function with a JSON object of named arguments | 200 |
| `GET /rpc/{function}?argument=value` | calls a function read-only | 200 |
| `GET /` | OpenAPI 3.1 description of the schema, for the caller's role | 200 |

Every method on a table answers with a JSON array of the rows involved. `PATCH` and `DELETE` require at least one filter.

### Headers

Headers that rest would not apply are refused rather than ignored:

- `Accept` must allow `application/json` (`*/*` and `application/*` are enough; without `Accept`, anything goes): otherwise 406 `not_acceptable`.
- `Accept: application/vnd.baseveo.object+json` asks for exactly one row, returned as an object with this content type, on a table or a function that returns rows. It must be named explicitly: a wildcard gives the usual array. Zero rows: 404 `not_found`, reason `no_rows`; several: 406 `not_acceptable`, reason `multiple_rows`. A write that does not touch exactly one row is then rolled back: nothing changes. With `return=minimal`, it is refused (`object_with_minimal_return`).
- `Range` is refused (400 `unsupported_header`): pagination goes through `limit` and `offset`.
- `Prefer` only accepts what the request applies; any other preference gives 400 `unsupported_preference` (accepted values in `expected`), and two contradictory values 400 `conflicting_preferences`:
  - read: `count=exact` (visible rows that pass the filters, without `limit` or `offset`), `count=planned` (planner estimate, without reading the table) or `count=estimated` (exact up to `MAX_ROWS`, estimated beyond);
  - write: `return=representation` (default) or `return=minimal`: no body, 201 for `POST`, 204 for `PATCH` and `DELETE`. The statement has no `RETURNING`: the role needs neither `SELECT` nor a select policy, which allows writing to a table it cannot read. `select` is then refused (`select_with_minimal_return`);
  - `/rpc`: `return=representation`, and `count` for a function that returns rows.
- `Accept-Profile` (read, `GET /`) and `Content-Profile` (write, `POST /rpc`) choose the schema among those in `DB_SCHEMAS`; without them, the first one. A schema that is not exposed gives 406 `not_acceptable`, reason `unknown_schema`, with the exposed schemas in `expected`. The response names the schema served in `Content-Profile`. Relations only link tables of the same schema.

Upsert: `POST` with `Prefer: resolution=merge-duplicates` updates, with the columns sent, a row whose key exists; `resolution=ignore-duplicates` leaves it as is and omits it from the response. `on_conflict=col1,col2` chooses the unique constraint (the primary key by default). `PUT /{table}?id=eq.1` replaces a whole row or creates it: an `eq` filter on each primary key column and nothing else, a body that gives every column with the same key values. Reasons: `on_conflict_without_resolution`, `missing_conflict_target`, `missing_primary_key`, `invalid_put_filter`, `incomplete_row`, `primary_key_mismatch`.

A read, or a call to a function that returns rows, answers `Content-Range`: the rows returned, counted from 0, then the total if it was requested (`0-19/134`, `0-19/*`, `*/0` when no row comes back). The status stays 200.

The estimates of `count=planned` and `count=estimated` take RLS policies into account in the plan, but come from statistics on the whole table: a role can deduce an order of magnitude of its size. Like a read, they need `SELECT` on the table. `count=exact` only counts visible rows.

On a table or a view, the rows and an exact total (`count=exact`, or `count=estimated` up to `MAX_ROWS`) come from one snapshot of the database: a write that commits during the read shows in both or in neither. This does not cover what a `VOLATILE` function in a policy or a view reads by itself. A function that returns rows is called once for the rows and once more for the total, so its total may include a write made in between. Two pages are two requests: rows added or deleted between them can shift the next page and change its total.

### Parameters

- `select=id,title`: columns returned (all by default), also on writes. `alias:column` renames a column, `column::type` casts it (`id::text`, `tags::character varying[]`: letters, digits and `_`, then an optional `[]`; Postgres refuses an unknown type).
- JSON paths on a `json` or `jsonb` column, in `select`, filters, `or` and `order`: `data->key` returns `jsonb`, `data->>key` text, an integer targets an array element (`data->items->0->>sku`). In `select`, the output key is the last element of the path, unless aliased; a cast applies after the path (`data->>age::int`). A filter on `->` compares as `jsonb`: `data->age=gt.18`, `data->name=eq."cat"`. Error: `malformed_json_path`.
- Relations: `select=title,author:users(email),comments(*)`. They come from foreign keys between tables of the schema: the table read references the related table (an object or `null`), the related table references the table read (an array, or an object if the key is unique), or a junction table links the two through two foreign keys included in its primary key or a unique constraint (an array). Relations nest. When two keys link the same tables, name the key or its column: `users!posts_author_id_fkey(email)`, `users!author_id(email)` (otherwise `ambiguous_relationship`, possible forms in `expected`). Filters, `or`, ordering and pagination of a relation: prefixed by its output name, `comments.approved=is.true`, `comments.order=id.desc`, `comments.limit=5`, `posts.comments.hidden=is.false`. `!inner` (`users!inner(email)`) only keeps the rows read that have a matching related row. The RLS of each related table applies: an invisible row does not appear. At most 10 relations per request; an array is only bounded by its `limit`. Views have no relations. A write also returns its rows' relations, as they were before the statement for the tables it does not itself change; `!inner` is refused there (`inner_on_write`).
- Filters `column=operator.value`, combined with AND. `not.` prefix for negation: `done=not.is.true`. Values are converted to the column's type by Postgres.
  - Comparison: `eq`, `neq`, `gt`, `gte`, `lt`, `lte`, `isdistinct` (`IS DISTINCT FROM`, which treats `NULL` as a value), `is` (`null`, `true`, `false`, `unknown`), `in.(a,b,"c,d")`. In a list, double quotes protect a value's commas; between them, `\"` is a quote and `\\` a backslash (`name=in.("say \"hi\"",plain)`). Any other escape gives `malformed_list`, with the position.
  - Text: `like` and `ilike`, where `*` is the only wildcard: `\*` is a literal star and `\\` a backslash, while `%` and `_` stand for themselves (`title=like.100%25` only matches `100%`; for any single character, use `match`); `match` and `imatch` (regular expressions `~` and `~*`).
  - Arrays, ranges and `jsonb`: `cs` (`@>`), `cd` (`<@`), `ov` (`&&`), `sl` (`<<`), `sr` (`>>`), `nxl` (`&<`), `nxr` (`&>`), `adj` (`-|-`): `tags=cs.{cat,dog}`, `period=ov.[2026-01-01,2026-02-01)`.
  - Full text: `fts` (`to_tsquery`), `plfts` (`plainto_tsquery`), `phfts` (`phraseto_tsquery`), `wfts` (`websearch_to_tsquery`), with an optional configuration: `body=wfts(english).black cat`. A `tsvector` column is compared as is, any other goes through `to_tsvector`. An unknown configuration gives `invalid_input`.
  - Quantifiers: `eq`, `neq`, `gt`, `gte`, `lt`, `lte`, `like`, `ilike`, `match` and `imatch` accept `(any)` or `(all)` before a list in Postgres array format: `name=like(any).{a*,b*}`, `id=eq(any).{1,2}`. The array format has its own backslash escapes, read before those of `like`: a literal star is `{"\\*"}`. Error: `unknown_quantifier`.
- `or=(age.lt.18,age.gt.65)` and `and=(…)`, nestable (`or=(status.eq.draft,and(status.eq.published,author_id.eq.7))`), with `not.` in front (`not.or=(…)`): each element is a `column.operator.value` filter; double quotes protect a value's commas and parentheses (`title.eq."a, b"`), with the same escapes as in a list (`title.eq."a \"b\""`). Several `or` are combined with AND with the other filters. Syntax error: `malformed_logical_filter`, with the position.
- `order=column.desc.nullslast,other`: ordering.
- `limit` and `offset`: pagination; at most `MAX_ROWS` rows per read.

Examples:

```
GET  /rest/v1/todos?select=id,title&done=is.false&order=id.desc&limit=20
POST /rest/v1/todos              [{"title":"milk"},{"title":"eggs","done":true}]
PATCH /rest/v1/todos?id=eq.4     {"done":true}
```

In a bulk insert, a column absent from one row takes its default value, even if other rows set it.

### Numbers

`numeric` (and `decimal`) and `bigint` (`int8`) values are written as JSON strings: `{"amount": "1000.10", "id": "9007199254740993"}`. A JSON number is read as a 64-bit float by JavaScript and most JSON libraries, which rounds `0.1 + 0.2`, changes amounts of money and makes two `bigint` keys above 2^53 equal. The string is Postgres's own text form, so `numeric(14,2)` keeps its trailing zeros (`"1000.00"`). This holds wherever a value leaves the service: columns read with or without `select` (`*` included), domains over these types, arrays (`["1.50", null]`), views, embedded relations, rows sent back by a write, a cast in `select` (`data->>price::numeric`) and the results of functions. `null` stays `null`. `smallint`, `integer`, `real` and `double precision` stay JSON numbers, and the content of `json` and `jsonb` columns is never rewritten.

Writes and filters take either form: `{"amount": "0.10"}` and `{"amount": 0.10}` both store 0.10, and `amount=eq.0.10` filters as before. Filters and `order` compare numbers, not text: `order=amount.desc` puts `"10.00"` before `"9.00"`. Send amounts as strings: a JSON number has already been rounded by the time it reaches the service. The OpenAPI description gives `numeric` as `{"type": "string", "format": "decimal"}` and `bigint` as a string of digits with an optional minus sign.

### Functions

`POST /rpc/add_todo` with `{"title": "milk"}` calls `add_todo(title => 'milk')`. Arguments are passed by name and converted to the declared type by Postgres; an absent argument takes its default value. When a function has several versions, the version called is the one whose argument names match exactly those sent (arguments with a default are optional).

The response depends on the return type:

- `RETURNS SETOF ...` or `RETURNS TABLE (...)`: a JSON array, empty if there are no rows;
- `RETURNS void`: `null`;
- other type: the JSON value, an object for a row type or `OUT` parameters.

`GET /rpc/{function}?argument=value` calls the function in a read-only transaction: parameters that carry an argument's name are arguments (a repeated parameter gives an array), the others are filters. A function that writes then answers 405 `method_not_allowed`, reason `read_only_sql_transaction`, with `Allow: POST`.

The result of a function that returns rows (`SETOF` a table or a composite type, `RETURNS TABLE (...)`, `SETOF record` with `OUT` parameters) reads like a table, with `GET` as with `POST` (filters in the URL): `select` with aliases, JSON paths and casts, filters, `or`, `order`, `limit`, `offset`, `Prefer: count`, single object. Relations do not apply. On any other function, a URL parameter, a count or a single object give `not_rows_result`.

```
GET /rest/v1/rpc/search_todos?term=milk&select=id,title&done=is.false&order=id.desc&limit=10
```

A `VARIADIC` argument receives a JSON array with `POST` (`{"numbers": [1, 2]}`), or the repeated parameter with `GET` (`?numbers=1&numbers=2`). A function whose only argument has no name receives the whole body of a `POST`: JSON for `json` and `jsonb`, the raw text for `text`, the bytes for `bytea`; with `GET`, it answers `body_required`.

Not callable: procedures, aggregates, `VARIADIC "any"` functions, those with an unnamed argument that is not the only one or not of one of these four types, and those that take or return internal types (triggers). `RAISE EXCEPTION` in a function gives `invalid_input` (400) with its message, its `detail` and its `hint`, sent to any caller. To choose the HTTP status, the function raises `ERRCODE = 'PTxyz'`, where `xyz` is an error status (400 to 599): `error` then takes the status name (`payment_required` for 402), `reason` is `raise_exception` and `code` the SQLSTATE.

```sql
RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402', DETAIL = 'The balance is 0.', HINT = 'Top up the account.';
```

To name the case, the function writes `DETAIL` as a JSON object: `reason` (in `snake_case`) becomes the response's `reason`, and `detail` its `detail`. Any other `DETAIL` is returned as is.

```sql
RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402',
  DETAIL = '{"reason": "insufficient_credit", "detail": "The balance is 0."}';
```

A `PTxyz` outside this range, or any other `ERRCODE` rest does not know, gives 500 `internal_error`.

### Errors

Error format: `{"error", "message"}`, plus optional fields that only appear when they have a value.

`error` is: `missing_identity` (401), `not_found` (404, unknown table, function or route), `method_not_allowed` (405, with the `Allow` header; also for a function that writes called with `GET`), `not_acceptable` (406, `Accept` without JSON, reason `unsupported_media_type`, or a schema that is not exposed, reason `unknown_schema`), `invalid_query` (400, invalid parameters, headers or body), `invalid_input` (400, refused by Postgres: type, NOT NULL, CHECK, `RAISE EXCEPTION`), `permission_denied` (403, privileges or RLS), `conflict` (409, unique or foreign key), `body_too_large` (413, over 1 MiB), `statement_timeout` (503), `internal_error` (500).

`reason` gives the precise case:

- `not_found`: `unknown_table`, `unknown_function`, `unknown_route`;
- `invalid_query`: `unknown_column`, `unknown_operator`, `malformed_filter`, `invalid_is_value`, `malformed_list`, `unknown_order_modifier`, `invalid_integer`, `unexpected_parameter`, `missing_filter`, `invalid_body`, `empty_body`, `too_many_row_shapes`, `unknown_argument`, `no_matching_version`, `ambiguous_version`, `unsupported_preference`, `conflicting_preferences`, `unsupported_header`, `select_with_minimal_return`, `object_with_minimal_return`, `malformed_logical_filter`, `malformed_select`, `unknown_relationship`, `ambiguous_relationship`, `too_many_relationships`, `inner_on_write`, `malformed_json_path`, `unknown_quantifier`, `body_required`, `not_rows_result`;
- `not_found` and `not_acceptable` for a single object: `no_rows`, `multiple_rows`;
- Postgres errors: the name of the Postgres condition, for example `unique_violation`, `foreign_key_violation`, `not_null_violation`, `check_violation`, `invalid_text_representation`, `insufficient_privilege` or `raise_exception`, or `read_only_sql_transaction`.

Request errors:

- `parameter`: the URL parameter involved, or `body`;
- `position`: character of its value (or of the JSON body) where parsing failed, starting at 1;
- `expected`: what was accepted at that point (operators, ordering modifiers, a function's versions);
- `suggestion`: the closest existing name to an unknown column, argument, operator, table or function. Only names the caller holds a privilege on are suggested: a table or column without any grant to the caller's role, or a function it may not execute, never appears.

```json
{"error": "invalid_query", "reason": "unknown_operator", "message": "invalid query: unknown operator \"eqq\"",
 "parameter": "id", "position": 5, "expected": ["eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts"], "suggestion": "eq"}
```

Postgres errors: `code` (SQLSTATE), `hint`, `table`, `column`, `constraint` and `columns` (columns of the constraint or unique index, read from the catalog). `detail` often quotes row values (`Key (email)=(…) already exists`), including from rows that RLS hides: it is only returned to `service_role`, and for any error raised by `RAISE EXCEPTION` without `ERRCODE` (SQLSTATE `P0001`), whose `DETAIL` and `HINT` the function's author writes for the caller:

```json
{"error": "conflict", "reason": "unique_violation", "message": "duplicate key value violates unique constraint \"profiles_email_unique\"",
 "code": "23505", "table": "profiles", "constraint": "profiles_email_unique", "columns": ["email"]}
```

### OpenAPI description

`GET /rest/v1/` returns an OpenAPI 3.1 description of the schema chosen by `Accept-Profile`, as `application/openapi+json`: paths of tables and views with the allowed methods, `/rpc` paths of functions, and a JSON schema per table (types, whether `NULL` is allowed, default value, primary key, `COMMENT ON` comments). Required properties are those an insert must give: `NOT NULL` without a default value.

It only shows what the caller's role can use: a table if there is a privilege, each method according to the matching privilege (`SELECT`, `INSERT`, `UPDATE`, `DELETE`), the columns on which it has one, and the functions it can execute, which includes those `PUBLIC` can execute (see below). RLS, for its part, does not show up there: it applies to rows.

## Making a table accessible

At startup, the service creates the `anon`, `authenticated` and `service_role` roles, and the functions `baseveo.user_id()`, `baseveo.role()`, `baseveo.user_metadata()` and `baseveo.app_metadata()` (the token's objects as `jsonb`, `{}` without a token), `baseveo.jwt()` (all the token's claims as `jsonb`, passed by the gateway in `X-Baseveo-Claims`), `baseveo.aal()` (`aal1` or `aal2`, `null` without a token) and `baseveo.is_anonymous()`. For example `USING (baseveo.aal() = 'aal2')` restricts a table to sessions verified by a second factor. A password sign-in gives an `aal1` session even to a user who has enrolled a factor, until they verify it: a table meant for those users must require `aal2` in its policies. A new table is only accessible to `service_role`; for the other roles, it must be granted and framed by policies:

```sql
CREATE TABLE todos (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner uuid NOT NULL DEFAULT baseveo.user_id(),
    title text NOT NULL,
    done boolean NOT NULL DEFAULT false
);
ALTER TABLE todos ENABLE ROW LEVEL SECURITY;
GRANT SELECT, INSERT, UPDATE, DELETE ON todos TO authenticated;
CREATE POLICY own_todos ON todos
    USING (owner = baseveo.user_id())
    WITH CHECK (owner = baseveo.user_id());
```

Anonymous users have the `authenticated` role, like users who signed in: a policy that must keep them out checks `NOT baseveo.is_anonymous()`.

Only `app_metadata`, which only `service_role` writes, is suitable for access decisions; the user writes `user_metadata` however they like. For example, to restrict a table to subscribers:

```sql
CREATE POLICY paying_readers ON reports FOR SELECT
    USING (baseveo.app_metadata()->>'plan' = 'pro');
```

A view runs with its owner's privileges and bypasses RLS: create exposed views `WITH (security_invoker = true)`.

## Making a function callable

Postgres grants `EXECUTE` to `PUBLIC` when each function is created: without care, `anon` can call any function in the exposed schema. Revoke this privilege, then grant it to the intended roles:

```sql
CREATE FUNCTION add_todo(title text) RETURNS todos
    LANGUAGE sql AS $$ INSERT INTO todos (title) VALUES (title) RETURNING * $$;
REVOKE EXECUTE ON FUNCTION add_todo(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION add_todo(text) TO authenticated;
```

To apply this to every function this role creates afterwards: `ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;`. Helper functions that clients should not call belong in a schema that is not exposed (not in `DB_SCHEMAS`).

A function runs with the caller's role, and therefore under RLS. A `SECURITY DEFINER` function runs with its owner's privileges and bypasses RLS: keep it for cases that require it, check the caller with `baseveo.user_id()` inside, and set its `search_path` (`SET search_path = ''` and qualified names).

Never build SQL text from a function's arguments. The service connects as the database owner and switches to the caller's role only inside each request's transaction, so SQL assembled from client values runs in a session that can return to the owner's role, beyond every grant and policy. When a function needs dynamic SQL, pass values as parameters and quote identifiers, choosing them from a fixed list:

```sql
EXECUTE format('SELECT count(*) FROM %I WHERE owner = $1', table_name) USING baseveo.user_id();
```

Here `table_name` must first be checked against the tables the function allows: `%I` quotes a name, it does not limit which one.

## SQL interface

From 1.0.0, what this section lists keeps working within a major version: policies and queries may rely on it. Anything else in the `rest` schema, and the `request.*` settings the service sets in each transaction, is internal and may change.

- The request roles: `anon`, `authenticated` and `service_role`.
- The functions `baseveo.user_id()` (`uuid`), `baseveo.role()` (`text`), `baseveo.user_metadata()` and `baseveo.app_metadata()` (`jsonb`), `baseveo.jwt()` (`jsonb`), `baseveo.aal()` (`text`) and `baseveo.is_anonymous()` (`boolean`), as described in "Making a table accessible". The claims inside `baseveo.jwt()` are those that `baseveo-auth` documents.

## Configuration

| Variable | Default | Role |
| --- | --- | --- |
| `DATABASE_URL` | required | The login role requests run from. It must be `NOINHERIT`, a member of `anon`, `authenticated` and `service_role` and of nothing else, and own nothing: the service checks this at start-up and refuses to serve otherwise. See "The login role" |
| `OWNER_DATABASE_URL` | required | The owner of the `rest` and `baseveo` schemas and of the `baseveo.*` helpers (`baseveo_platform` in `baseveo-infra`), used only at start-up to run the migrations. On first start it needs the right to create the request roles (a superuser, or `CREATEROLE`) |
| `GATEWAY_SECRET` | required | The service's own secret, which the gateway sends in `X-Baseveo-Gateway-Secret`; at least 32 bytes. Without it, every route except `/healthz` and `/readyz` answers 401 |
| `DB_SCHEMAS` | `public` | Exposed schemas, comma-separated; the first is the default. `auth`, `rest`, `storage`, `baseveo`, `pg_catalog` and `information_schema` are refused |
| `DB_SCHEMA` | | A single exposed schema, accepted instead of `DB_SCHEMAS`; giving both is an error |
| `MAX_ROWS` | `1000` | Maximum rows per read |
| `STATEMENT_TIMEOUT` | `10s` | Maximum duration of an SQL query |
| `PORT` | `8002` | Listening port |

### The login role

A request runs SQL that the project writes, in its policies and functions, and a `RESET ROLE` there returns to the user the service connects as. That user is therefore a login role that can only switch to the request roles, as PostgREST's authenticator; the owner of the project's tables is only used for migrations:

```sql
CREATE ROLE baseveo_authenticator LOGIN NOINHERIT PASSWORD '…';
GRANT anon, authenticated, service_role TO baseveo_authenticator;
```

`baseveo-infra` creates it. From such a role, a request can still switch to `service_role`, which reads and writes every table granted to it, but it can never own, alter or drop the project's objects.

`GET /healthz` answers without the gateway secret: `{"service":"rest","status":"ok","version"}`, the version being the release tag, or `dev` for a local build. Through the gateway: `GET /rest/v1/healthz` with an API key.

`GET /readyz` says whether the service can serve requests now, where `/healthz` only says that its process runs. It answers 200, or 503 when the database does not answer: `{"service":"rest","status":"unavailable","version":"v1.2.3","checks":{"database":"unavailable"}}`. The reason is in the service's log (`not ready`, then `ready again`), never in the answer. The service recovers by itself: restarting it would not help. The checks last 2 seconds at most, and nothing listens before the migrations are applied. In the image, `/rest healthcheck` asks for it and exits with 1 when the service is not ready.

## Checking

The `e2e` workflow tests the proposed merge on internal pull requests (except Dependabot) and can also run manually. It builds this checkout with the other stack components and runs the [SDK end-to-end suite](https://github.com/Baseveo/baseveo-js#end-to-end-tests-from-source). The job summary lists the exact revisions.

```bash
make check
```

Runs golangci-lint, the unit tests (with the race detector) then the build.

Integration tests, on a throwaway Postgres and as a superuser (they create roles, among them the `rest_tests_login` login role every request runs from, and drop the `integration` schema):

```bash
docker run -d --rm --name baseveo-rest-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55463:5432 postgres:18
BASEVEO_REST_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55463/postgres?sslmode=disable' make test-integration
docker stop baseveo-rest-test-db
```

## Planned work

What is planned, and the known gaps, are described in the [issues of this repository](https://github.com/Baseveo/baseveo-rest/issues). This README describes only what exists.

## License

Apache-2.0, see `LICENSE`. The image holds the licenses of its dependencies in `/licenses`. Contributions are signed off with `git commit -s` (DCO), see [CONTRIBUTING.md](https://github.com/Baseveo/.github/blob/main/CONTRIBUTING.md).
