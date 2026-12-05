# baseveo-rest

API REST sur les tables et vues d'un schéma Postgres. Chaque requête s'exécute avec le rôle Postgres de l'appelant, pour que les politiques de sécurité au niveau des lignes (RLS) s'appliquent.

Fait partie de Baseveo, une plateforme backend-as-a-service open source. Vue d'ensemble des services : `baseveo-docs/architecture.md`. Choix de conception : `baseveo-docs/decisions/0004-api-rest.md`.

## API

Le gateway publie le service sous `/rest/v1` et retire ce préfixe. Il fournit aussi l'identité de l'appelant dans `X-Baseveo-Role` et `X-Baseveo-User-Id` ; sans elle, le service répond 401.

| Méthode | Effet | Succès |
| --- | --- | --- |
| `GET /{table}` | lit les lignes | 200 |
| `POST /{table}` | insère un objet JSON ou un tableau d'objets | 201 |
| `PATCH /{table}?filtres` | met à jour les lignes filtrées avec un objet JSON | 200 |
| `DELETE /{table}?filtres` | supprime les lignes filtrées | 200 |

Chaque méthode répond un tableau JSON des lignes concernées. `PATCH` et `DELETE` exigent au moins un filtre.

### Paramètres

- `select=id,title` : colonnes renvoyées (toutes par défaut), aussi sur `POST`, `PATCH` et `DELETE`.
- Filtres `colonne=opérateur.valeur`, combinés par ET : `eq`, `neq`, `gt`, `gte`, `lt`, `lte`, `like` et `ilike` (`*` comme joker), `is` (`null`, `true`, `false`, `unknown`), `in.(a,b,"c,d")`. Préfixe `not.` pour la négation : `done=not.is.true`. Les valeurs sont converties dans le type de la colonne par Postgres.
- `order=colonne.desc.nullslast,autre` : tri.
- `limit` et `offset` : pagination ; au plus `MAX_ROWS` lignes par lecture.

Exemples :

```
GET  /rest/v1/todos?select=id,title&done=is.false&order=id.desc&limit=20
POST /rest/v1/todos              [{"title":"lait"},{"title":"œufs","done":true}]
PATCH /rest/v1/todos?id=eq.4     {"done":true}
```

Dans un insert en lot, une colonne absente d'une ligne prend sa valeur par défaut, même si d'autres lignes la renseignent.

### Erreurs

`{"error", "message"}` avec : `missing_identity` (401), `not_found` (404), `invalid_query` (400, paramètres ou corps invalides), `invalid_input` (400, refusé par Postgres : type, NOT NULL, CHECK), `permission_denied` (403, droits ou RLS), `conflict` (409, clé unique ou étrangère), `body_too_large` (413, au-delà de 1 Mio), `statement_timeout` (503).

## Rendre une table accessible

Le service crée au démarrage les rôles `anon`, `authenticated` et `service_role`, et les fonctions `baseveo.user_id()` et `baseveo.role()`. Une nouvelle table n'est accessible qu'à `service_role` ; pour les autres rôles, il faut l'accorder et l'encadrer par des politiques :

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

Une vue s'exécute avec les droits de son propriétaire et contourne la RLS : créer les vues exposées avec `WITH (security_invoker = true)`.

## Configuration

| Variable | Défaut | Rôle |
| --- | --- | --- |
| `DATABASE_URL` | obligatoire | Connexion en superutilisateur au premier démarrage, qui crée les rôles |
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
- Appel de fonctions (`/rpc/...`) et spec OpenAPI générée depuis le schéma.

## Licence

Apache-2.0, voir `LICENSE`. Contributions signées avec `git commit -s` (DCO), voir `baseveo-docs/CONTRIBUTING.md`.
