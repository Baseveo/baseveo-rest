# baseveo-rest

Service Go de Baseveo : API REST sur un schéma Postgres, exécutée avec le rôle de l'appelant. API et configuration dans `README.md`.

## Commandes

- `make test` : tests unitaires (`go test -race ./...`), sans base de données
- `make test-integration` : tests sur un vrai Postgres ; demande `BASEVEO_REST_TEST_DATABASE_URL` vers une base jetable, en superutilisateur
- `make lint` : golangci-lint v2, fichiers `integration` compris
- `make check` : lint, tests unitaires et compilation, à lancer avant de rendre une modification
- CI (`.github/workflows/check.yml`, à chaque push sur `main` et pull request) : lint, `make test build`, puis `make test-integration` sur un Postgres 18 jetable
- Release (`.github/workflows/release.yml`, à chaque tag `v*.*.*`) : image amd64 et arm64 poussée sur `ghcr.io/baseveo/baseveo-rest`, voir `baseveo-docs/releasing.md`

## Structure

- `internal/query` : paramètres et corps de requête vers SQL paramétré (`build.go` pour les tables, `call.go` pour `/rpc`), sans accès à la base ; erreurs structurées dans `errors.go` (décision 0016)
- `internal/suggest` : nom connu le plus proche d'un nom mal tapé, pour les suggestions des erreurs
- `internal/tables` : API HTTP, identité de l'appelant, interface `Database` et erreurs
- `internal/postgres` : lecture du catalogue (tables, et fonctions appelables dans `functions.go`), exécution en `SET LOCAL ROLE`, traduction des erreurs Postgres et suggestions de noms (`errors.go`), migrations embarquées (`migrations/`)
- `internal/config` : variables d'environnement

## Règles de sécurité à ne pas casser

- Aucun texte de la requête n'entre dans le SQL : les identifiants viennent du catalogue (et sont quotés), les valeurs sont toujours des paramètres liés.
- Chaque requête tourne dans sa propre transaction avec `SET LOCAL ROLE` et `set_config(..., true)` : rien ne fuit d'une requête à l'autre via le pool.
- Le rôle vient d'une liste fermée (`anon`, `authenticated`, `service_role`) ; `authenticated` exige un ID utilisateur.
- `PATCH` et `DELETE` exigent un filtre.
- Le `detail` d'une erreur Postgres ne part qu'à `service_role` ou pour un `RAISE EXCEPTION` (`P0001`) : il cite des valeurs de lignes que la RLS peut cacher à l'appelant (`writeDatabaseError`).

## Conventions

- Imports groupés stdlib, externes, puis `github.com/baseveo`.
- Tests unitaires table-driven avec testify ; ceux de `internal/query` comparent le SQL et les arguments exacts.
- Une nouvelle migration est un nouveau fichier `NNNN_nom.sql` ; ne jamais modifier une migration déjà livrée.
- Le lanceur de migrations (`migrate`) et l'exécution avec le rôle de l'appelant (`callerrole`) viennent de `github.com/baseveo/baseveo-go`, vendorisé dans `vendor/` : après un nouveau tag de baseveo-go, `go get github.com/baseveo/baseveo-go@<tag> && go mod tidy && go mod vendor`.
- Toutes les routes sauf `GET /healthz` s'enregistrent sur le mux `api`, enveloppé par `gatewayauth` (baseveo-go) : rien d'autre sur le mux racine, sinon la route accepte des en-têtes d'identité de n'importe qui.
