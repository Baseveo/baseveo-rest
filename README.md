# baseveo-rest

API REST sur les tables, vues et fonctions d'un schéma Postgres. Chaque requête s'exécute avec le rôle Postgres de l'appelant, pour que les politiques de sécurité au niveau des lignes (RLS) s'appliquent.

Fait partie de Baseveo, une plateforme backend-as-a-service open source. Vue d'ensemble des services : `baseveo-docs/architecture.md`. Choix de conception : `baseveo-docs/decisions/0004-api-rest.md`.

## API

Le gateway publie le service sous `/rest/v1` et retire ce préfixe. Il fournit aussi l'identité de l'appelant dans `X-Baseveo-Role` et `X-Baseveo-User-Id` ; sans elle, le service répond 401.

| Méthode | Effet | Succès |
| --- | --- | --- |
| `GET /{table}` | lit les lignes | 200 |
| `POST /{table}` | insère un objet JSON ou un tableau d'objets | 201 |
| `PATCH /{table}?filtres` | met à jour les lignes filtrées avec un objet JSON | 200 |
| `DELETE /{table}?filtres` | supprime les lignes filtrées | 200 |
| `POST /rpc/{fonction}` | appelle une fonction avec un objet JSON d'arguments nommés | 200 |

Chaque méthode sur une table répond un tableau JSON des lignes concernées. `PATCH` et `DELETE` exigent au moins un filtre. Choix de conception de cette API étendue : `baseveo-docs/decisions/0017-api-rest-complete.md`.

### En-têtes

Les en-têtes que rest n'appliquerait pas sont refusés plutôt qu'ignorés :

- `Accept` doit admettre `application/json` (`*/*` et `application/*` suffisent ; sans `Accept`, tout va) : sinon 406 `not_acceptable`.
- `Accept: application/vnd.baseveo.object+json` demande exactement une ligne, renvoyée en objet avec ce type de contenu, sur une table (pas sur `/rpc`). Il faut le nommer : un joker donne le tableau habituel. Zéro ligne : 404 `not_found`, raison `no_rows` ; plusieurs : 406 `not_acceptable`, raison `multiple_rows`. Une écriture qui ne touche pas exactement une ligne est alors annulée : rien ne change. Avec `return=minimal`, il est refusé (`object_with_minimal_return`).
- `Range` est refusé (400 `unsupported_header`) : la pagination passe par `limit` et `offset`.
- `Prefer` n'accepte que ce que la requête applique ; toute autre préférence donne 400 `unsupported_preference` (les valeurs acceptées dans `expected`), et deux valeurs contraires 400 `conflicting_preferences` :
  - lecture : `count=exact` (lignes visibles qui passent les filtres, sans `limit` ni `offset`), `count=planned` (estimation du planificateur, sans lire la table) ou `count=estimated` (exact jusqu'à `MAX_ROWS`, estimé au-delà) ;
  - écriture : `return=representation` (par défaut) ou `return=minimal` : pas de corps, 201 pour `POST`, 204 pour `PATCH` et `DELETE`. L'instruction n'a pas de `RETURNING` : le rôle n'a besoin ni de `SELECT` ni d'une politique de lecture, ce qui permet d'écrire dans une table qu'il ne peut pas lire. `select` est alors refusé (`select_with_minimal_return`) ;
  - `/rpc` : `return=representation` seulement.

Upsert : `POST` avec `Prefer: resolution=merge-duplicates` met à jour, avec les colonnes envoyées, une ligne dont la clé existe ; `resolution=ignore-duplicates` la laisse telle quelle et l'omet de la réponse. `on_conflict=col1,col2` choisit la contrainte unique (par défaut la clé primaire). `PUT /{table}?id=eq.1` remplace une ligne entière ou la crée : un filtre `eq` sur chaque colonne de la clé primaire et rien d'autre, un corps qui donne toutes les colonnes avec les mêmes valeurs de clé. Raisons : `on_conflict_without_resolution`, `missing_conflict_target`, `missing_primary_key`, `invalid_put_filter`, `incomplete_row`, `primary_key_mismatch`.

Une lecture répond `Content-Range` : les lignes renvoyées, comptées à partir de 0, puis le total s'il a été demandé (`0-19/134`, `0-19/*`, `*/0` quand aucune ligne ne revient). Le statut reste 200.

Les estimations de `count=planned` et `count=estimated` tiennent compte des politiques RLS dans le plan, mais viennent des statistiques de toute la table : un rôle peut en déduire un ordre de grandeur de sa taille. `count=exact` ne compte que les lignes visibles.

### Paramètres

- `select=id,title` : colonnes renvoyées (toutes par défaut), aussi sur les écritures. `alias:colonne` renomme une colonne.
- Relations : `select=title,author:users(email),comments(*)`. Elles viennent des clés étrangères entre tables du schéma : la table lue référence la table liée (un objet ou `null`), la table liée référence la table lue (un tableau, ou un objet si la clé est unique), ou une table de jonction relie les deux par deux clés étrangères comprises dans sa clé primaire ou une contrainte unique (un tableau). Les relations s'imbriquent. Quand deux clés relient les mêmes tables, nommer la clé ou sa colonne : `users!posts_author_id_fkey(email)`, `users!author_id(email)` (sinon `ambiguous_relationship`, formes possibles dans `expected`). Filtres, `or`, tri et pagination d'une relation : préfixés par son nom de sortie, `comments.approved=is.true`, `comments.order=id.desc`, `comments.limit=5`, `posts.comments.hidden=is.false`. `!inner` (`users!inner(email)`) ne garde que les lignes lues qui ont une ligne liée retenue. La RLS de chaque table liée s'applique : une ligne invisible n'apparaît pas. Au plus 10 relations par requête ; un tableau n'est borné que par sa `limit`. Les vues n'ont pas de relations. Une écriture renvoie aussi les relations de ses lignes, telles qu'elles étaient avant l'instruction pour les tables qu'elle ne modifie pas elle-même ; `!inner` y est refusé (`inner_on_write`).
- Filtres `colonne=opérateur.valeur`, combinés par ET : `eq`, `neq`, `gt`, `gte`, `lt`, `lte`, `like` et `ilike` (`*` comme joker), `is` (`null`, `true`, `false`, `unknown`), `in.(a,b,"c,d")`. Préfixe `not.` pour la négation : `done=not.is.true`. Les valeurs sont converties dans le type de la colonne par Postgres.
- `or=(age.lt.18,age.gt.65)` et `and=(…)`, imbriquables (`or=(status.eq.draft,and(status.eq.published,author_id.eq.7))`), avec `not.` devant (`not.or=(…)`) : chaque élément est un filtre `colonne.opérateur.valeur` ; des guillemets doubles protègent virgules et parenthèses d'une valeur (`title.eq."a, b"`). Plusieurs `or` se combinent par ET avec les autres filtres. Erreur de syntaxe : `malformed_logical_filter`, avec la position.
- `order=colonne.desc.nullslast,autre` : tri.
- `limit` et `offset` : pagination ; au plus `MAX_ROWS` lignes par lecture.

Exemples :

```
GET  /rest/v1/todos?select=id,title&done=is.false&order=id.desc&limit=20
POST /rest/v1/todos              [{"title":"lait"},{"title":"œufs","done":true}]
PATCH /rest/v1/todos?id=eq.4     {"done":true}
```

Dans un insert en lot, une colonne absente d'une ligne prend sa valeur par défaut, même si d'autres lignes la renseignent.

### Fonctions

`POST /rpc/add_todo` avec `{"title": "lait"}` appelle `add_todo(title => 'lait')`. Les arguments sont passés par leur nom et convertis dans le type déclaré par Postgres ; un argument absent prend sa valeur par défaut. Quand une fonction a plusieurs versions, la version appelée est celle dont les noms d'arguments correspondent exactement à ceux envoyés (arguments avec défaut facultatifs).

La réponse dépend du type de retour :

- `RETURNS SETOF ...` ou `RETURNS TABLE (...)` : un tableau JSON, vide s'il n'y a aucune ligne ;
- `RETURNS void` : `null` ;
- autre type : la valeur JSON, un objet pour un type ligne ou des paramètres `OUT`.

`/rpc` n'accepte aucun paramètre d'URL : filtrer, trier et paginer dans la fonction elle-même. Ne sont pas appelables : les procédures, les agrégats, les fonctions variadiques, celles dont un argument n'a pas de nom, et celles qui prennent ou renvoient des types internes (déclencheurs). `RAISE EXCEPTION` dans une fonction donne `invalid_input` (400) avec son message, son `detail` et son `hint`, envoyés à tout appelant. Pour choisir le statut HTTP, la fonction lève `ERRCODE = 'PTxyz'`, où `xyz` est un statut d'erreur (400 à 599) : `error` prend alors le nom du statut (`payment_required` pour 402), `reason` vaut `raise_exception` et `code` le SQLSTATE.

```sql
RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402', DETAIL = 'The balance is 0.', HINT = 'Top up the account.';
```

Pour nommer le cas, la fonction écrit `DETAIL` en objet JSON : `reason` (en `snake_case`) devient le `reason` de la réponse, et `detail` son `detail`. Tout autre `DETAIL` est renvoyé tel quel.

```sql
RAISE EXCEPTION 'no credit left' USING ERRCODE = 'PT402',
  DETAIL = '{"reason": "insufficient_credit", "detail": "The balance is 0."}';
```

Un `PTxyz` hors de cette plage, ou tout autre `ERRCODE` que rest ne connaît pas, donne 500 `internal_error`.

### Erreurs

Format de la décision 0016 : `{"error", "message"}`, plus des champs facultatifs qui n'apparaissent que s'ils ont une valeur.

`error` vaut : `missing_identity` (401), `not_found` (404, table, fonction ou route inconnue), `method_not_allowed` (405, avec l'en-tête `Allow`), `not_acceptable` (406, `Accept` sans JSON, raison `unsupported_media_type`), `invalid_query` (400, paramètres, en-têtes ou corps invalides), `invalid_input` (400, refusé par Postgres : type, NOT NULL, CHECK, `RAISE EXCEPTION`), `permission_denied` (403, droits ou RLS), `conflict` (409, clé unique ou étrangère), `body_too_large` (413, au-delà de 1 Mio), `statement_timeout` (503), `internal_error` (500).

`reason` précise le cas :

- `not_found` : `unknown_table`, `unknown_function`, `unknown_route` ;
- `invalid_query` : `unknown_column`, `unknown_operator`, `malformed_filter`, `invalid_is_value`, `malformed_list`, `unknown_order_modifier`, `invalid_integer`, `unexpected_parameter`, `missing_filter`, `invalid_body`, `empty_body`, `too_many_row_shapes`, `unknown_argument`, `no_matching_version`, `ambiguous_version`, `unsupported_preference`, `conflicting_preferences`, `unsupported_header`, `select_with_minimal_return`, `object_with_minimal_return`, `malformed_logical_filter`, `malformed_select`, `unknown_relationship`, `ambiguous_relationship`, `too_many_relationships`, `inner_on_write` ;
- `not_found` et `not_acceptable` pour un objet unique : `no_rows`, `multiple_rows` ;
- erreurs de Postgres : le nom de la condition Postgres, par exemple `unique_violation`, `foreign_key_violation`, `not_null_violation`, `check_violation`, `invalid_text_representation`, `insufficient_privilege` ou `raise_exception`.

Erreurs de requête :

- `parameter` : paramètre d'URL en cause, ou `body` ;
- `position` : caractère de sa valeur (ou du corps JSON) où la lecture a échoué, à partir de 1 ;
- `expected` : ce qui était accepté à cet endroit (opérateurs, modificateurs de tri, versions d'une fonction) ;
- `suggestion` : nom existant le plus proche d'une colonne, d'un argument, d'un opérateur, d'une table ou d'une fonction inconnus.

```json
{"error": "invalid_query", "reason": "unknown_operator", "message": "invalid query: unknown operator \"eqq\"",
 "parameter": "id", "position": 5, "expected": ["eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "is", "isdistinct", "in", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "fts", "plfts", "phfts", "wfts"], "suggestion": "eq"}
```

Erreurs de Postgres : `code` (SQLSTATE), `hint`, `table`, `column`, `constraint` et `columns` (colonnes de la contrainte ou de l'index unique, lues dans le catalogue). `detail` cite souvent des valeurs de lignes (`Key (email)=(…) already exists`), y compris de lignes que la RLS cache : il n'est renvoyé qu'à `service_role`, et pour toute erreur levée par `RAISE EXCEPTION` sans `ERRCODE` (SQLSTATE `P0001`), dont l'auteur de la fonction écrit le `DETAIL` et le `HINT` pour l'appelant :

```json
{"error": "conflict", "reason": "unique_violation", "message": "duplicate key value violates unique constraint \"profiles_email_unique\"",
 "code": "23505", "table": "profiles", "constraint": "profiles_email_unique", "columns": ["email"]}
```

## Rendre une table accessible

Le service crée au démarrage les rôles `anon`, `authenticated` et `service_role`, et les fonctions `baseveo.user_id()`, `baseveo.role()`, `baseveo.user_metadata()` et `baseveo.app_metadata()` (les objets du jeton en `jsonb`, `{}` sans jeton). Une nouvelle table n'est accessible qu'à `service_role` ; pour les autres rôles, il faut l'accorder et l'encadrer par des politiques :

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

Seul `app_metadata`, que `service_role` écrit seul, convient pour décider d'un accès ; l'utilisateur écrit `user_metadata` comme il veut. Par exemple, pour réserver une table aux abonnés :

```sql
CREATE POLICY paying_readers ON reports FOR SELECT
    USING (baseveo.app_metadata()->>'plan' = 'pro');
```

Une vue s'exécute avec les droits de son propriétaire et contourne la RLS : créer les vues exposées avec `WITH (security_invoker = true)`.

## Rendre une fonction appelable

Postgres accorde `EXECUTE` à `PUBLIC` à la création de chaque fonction : sans précaution, `anon` peut appeler toute fonction du schéma exposé. Retirer ce droit, puis l'accorder aux rôles voulus :

```sql
CREATE FUNCTION add_todo(title text) RETURNS todos
    LANGUAGE sql AS $$ INSERT INTO todos (title) VALUES (title) RETURNING * $$;
REVOKE EXECUTE ON FUNCTION add_todo(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION add_todo(text) TO authenticated;
```

Pour l'appliquer à toutes les fonctions créées ensuite par ce rôle : `ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;`.

Une fonction s'exécute avec le rôle de l'appelant, donc sous la RLS. Une fonction `SECURITY DEFINER` s'exécute avec les droits de son propriétaire et contourne la RLS : la réserver aux cas qui l'exigent, vérifier l'appelant avec `baseveo.user_id()` à l'intérieur, et fixer son `search_path` (`SET search_path = ''` et noms qualifiés).

## Configuration

| Variable | Défaut | Rôle |
| --- | --- | --- |
| `DATABASE_URL` | obligatoire | Connexion en superutilisateur au premier démarrage, qui crée les rôles |
| `GATEWAY_SECRET` | obligatoire | Secret propre au service, que le gateway envoie dans `X-Baseveo-Gateway-Secret` ; 32 octets au moins. Sans lui, toute route sauf `/healthz` répond 401 |
| `DB_SCHEMA` | `public` | Schéma exposé ; `auth`, `rest`, `storage` et `baseveo` sont refusés |
| `MAX_ROWS` | `1000` | Lignes maximum par lecture |
| `STATEMENT_TIMEOUT` | `10s` | Durée maximum d'une requête SQL |
| `PORT` | `8002` | Port d'écoute |

## Vérifier

```bash
make check
```

Lance golangci-lint, les tests unitaires (avec le détecteur de race) puis la compilation.

Tests d'intégration, sur un Postgres jetable et en superutilisateur (ils créent des rôles et suppriment le schéma `integration`) :

```bash
docker run -d --rm --name baseveo-rest-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55463:5432 postgres:18
BASEVEO_REST_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55463/postgres?sslmode=disable' make test-integration
docker stop baseveo-rest-test-db
```

## Pas encore fait

- Relations imbriquées dans `select`, renommage et cast de colonnes, filtres `or`.
- Upsert, `Prefer: return=minimal`, comptage du total (`Content-Range`).
- `/rpc` : appel en `GET` (fonctions `STABLE`), filtres sur le résultat, arguments variadiques.
- Spec OpenAPI générée depuis le schéma.

## Licence

Apache-2.0, voir `LICENSE`. Contributions signées avec `git commit -s` (DCO), voir `baseveo-docs/CONTRIBUTING.md`.
